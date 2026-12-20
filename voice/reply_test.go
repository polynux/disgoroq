package voice

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"polynux/disgoroq/ai"
	"polynux/disgoroq/config"
)

// stage is a step of a voice turn that a test holds: it signals that the step has begun, then
// waits to be released. Only the first turn's step is held.
type stage struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newStage() *stage { return &stage{entered: make(chan struct{}), release: make(chan struct{})} }

func (s *stage) hold() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		close(s.entered)
		<-s.release
	})
}

// scriptedSTT hears its texts in order.
type scriptedSTT struct {
	mu    sync.Mutex
	texts []string
	calls int
	held  *stage
	err   error // returned by every transcription, when set
}

func (s *scriptedSTT) Transcribe(ctx context.Context, audio []byte) (string, error) {
	s.held.hold()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return "", s.err
	}
	text := s.texts[s.calls%len(s.texts)]
	s.calls++
	return text, nil
}
func (s *scriptedSTT) Close() error { return nil }

// numberedChat answers "réponse 1", "réponse 2"..., or replies[i] for the turns it has.
type numberedChat struct {
	mu      sync.Mutex
	turns   int
	replies []string
	held    *stage
	err     error // returned by every answer, when set
}

func (c *numberedChat) Chat(ctx context.Context, req *ai.ChatRequest) (*ai.ChatResponse, error) {
	c.held.hold()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	c.turns++
	if c.turns <= len(c.replies) {
		return &ai.ChatResponse{Content: c.replies[c.turns-1]}, nil
	}
	return &ai.ChatResponse{Content: fmt.Sprintf("réponse %d", c.turns)}, nil
}

// echoTTS "says" a text as the text's own bytes, so that playback tells which reply played.
// With failFirst, its first generation fails, and failedAt tells when.
type echoTTS struct {
	held      *stage
	failFirst bool
	mu        sync.Mutex
	calls     int
	failedAt  time.Time
	voices    []string
}

func (e *echoTTS) StreamStreaming(ctx context.Context, req *TTSRequest) (<-chan StreamChunk, error) {
	return nil, errors.New("replies are generated whole")
}
func (e *echoTTS) Generate(ctx context.Context, req *TTSRequest) ([]byte, error) {
	e.held.hold()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	e.voices = append(e.voices, req.VoiceID)
	if e.failFirst && e.calls == 1 {
		e.failedAt = time.Now()
		return nil, errors.New("voice engine down")
	}
	return []byte(req.Text), nil
}
func (e *echoTTS) Close() error { return nil }

type noMembersRest struct{ recordingRest }

func (noMembersRest) GetMember(snowflake.ID, snowflake.ID, ...rest.RequestOpt) (*discord.Member, error) {
	return nil, errors.New("no members in this test")
}

type played struct {
	text string
	at   time.Time
}

// orchestratorReplying is in voice in g1 with its silence checker running: turns end after
// 30 ms without audio, 100 ms of speech makes a turn, and gapMs and cooldownMs are the live
// reply timings.
func orchestratorReplying(t *testing.T, stt *scriptedSTT, tts *echoTTS, gapMs, cooldownMs int) (*Orchestrator, chan played) {
	t.Helper()
	o := orchestratorInVoice(tts, &recordingRest{})
	o.config.Audio.VADSilenceMs = 30
	o.config.Audio.VADSpeechMinMs = 100
	o.config.TTS.AlwaysSendText = false
	o.sttClient = stt
	o.aiService = &numberedChat{}
	o.repo = testVoiceRepo{voiceEnabled: true}
	caches := cache.New()
	caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 1}})
	o.client = &bot.Client{Rest: &noMembersRest{}, Caches: caches}
	live := config.DefaultConfig()
	live.Voice.ReplyGapMs, live.Voice.ReplyCooldownMs = gapMs, cooldownMs
	o.configRuntime = config.NewRuntime(live)

	plays := make(chan played, 4)
	o.playAudio = func(ctx context.Context, guildID string, pcm []byte, sampleRate int) error {
		plays <- played{text: string(pcm), at: time.Now()}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go o.silenceChecker(ctx, "g1", o.sessions["g1"])
	return o, plays
}

// say is frames×20 ms of speech from one person.
func say(o *Orchestrator, ssrc uint32, user string, frames int) {
	for range frames {
		o.handleAudio("g1", ssrc, user, discordFrame(8000))
	}
}

// listening waits until the bot listens again, after a reply it failed to say.
func listening(t *testing.T, o *Orchestrator) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for o.GetState("g1") != StateListening {
		require.True(t, time.Now().Before(deadline), "the bot never listened again")
		time.Sleep(5 * time.Millisecond)
	}
}

func nextPlayed(t *testing.T, plays chan played) played {
	t.Helper()
	select {
	case p := <-plays:
		return p
	case <-time.After(3 * time.Second):
		t.Fatal("no reply was played")
		return played{}
	}
}

// historyBecomes waits until the voice history is want: a reply joins it once played.
func historyBecomes(t *testing.T, o *Orchestrator, want []string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !assert.ObjectsAreEqual(want, historyTexts(o)) {
		if time.Now().After(deadline) {
			assert.Equal(t, want, historyTexts(o))
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func historyTexts(o *Orchestrator) []string {
	var texts []string
	for _, m := range o.sessions["g1"].History.GetHistory() {
		texts = append(texts, m.Content)
	}
	return texts
}

// A reply waits until nobody has spoken for the reply gap; a short noise does not drop it.
func TestAReplyWaitsForAQuietChannel(t *testing.T) {
	tts := &echoTTS{held: newStage()}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut"}}, tts, 300, 0)

	say(o, 1, "alice", 10)
	<-tts.held.entered
	say(o, 2, "bob", 2) // "hm": 40 ms, under the 100 ms of a turn
	hm := time.Now()
	close(tts.held.release)

	p := nextPlayed(t, plays)
	assert.Equal(t, "réponse 1", p.text)
	assert.GreaterOrEqual(t, p.at.Sub(hm), 290*time.Millisecond, "played before the channel was quiet")
}

// The reply to what people said comes in the voice chosen for the server.
func TestAReplyComesInTheServersVoice(t *testing.T) {
	tts := &echoTTS{}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut"}}, tts, 0, 0)
	o.config.TTS.DefaultVoice = "mia"
	o.repo = testVoiceRepo{voiceEnabled: true, voices: map[string]string{"g1": "chloe"}}

	say(o, 1, "alice", 10)
	assert.Equal(t, "réponse 1", nextPlayed(t, plays).text)
	tts.mu.Lock()
	defer tts.mu.Unlock()
	assert.Equal(t, []string{"chloe"}, tts.voices)
}

// Someone speaking while the reply is prepared drops it: the next reply answers both.
func TestSpeechWhileAReplyIsPreparedDropsIt(t *testing.T) {
	for _, step := range []string{"transcription", "speech synthesis"} {
		t.Run(step, func(t *testing.T) {
			held := newStage()
			stt := &scriptedSTT{texts: []string{"salut", "et toi"}}
			tts := &echoTTS{}
			if step == "transcription" {
				stt.held = held
			} else {
				tts.held = held
			}
			o, plays := orchestratorReplying(t, stt, tts, 50, 0)

			say(o, 1, "alice", 10)
			<-held.entered
			say(o, 2, "bob", 10)
			close(held.release)

			assert.Equal(t, "réponse 2", nextPlayed(t, plays).text)
			select {
			case p := <-plays:
				t.Fatalf("%q played too", p.text)
			case <-time.After(300 * time.Millisecond):
			}
			historyBecomes(t, o, []string{"salut", "et toi", "réponse 2"})
		})
	}
}

// Two replies are at least the cooldown apart.
func TestRepliesAreSpacedByTheCooldown(t *testing.T) {
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "ça va"}}, &echoTTS{}, 0, 600)

	say(o, 1, "alice", 10)
	first := nextPlayed(t, plays)
	say(o, 2, "bob", 10)
	second := nextPlayed(t, plays)

	require.Equal(t, []string{"réponse 1", "réponse 2"}, []string{first.text, second.text})
	assert.GreaterOrEqual(t, second.at.Sub(first.at), 550*time.Millisecond)
}

// Short sounds from several people, none a turn of its own, do not drop the reply: dropped,
// it would leave nothing to answer.
func TestShortSoundsFromSeveralPeopleKeepTheReply(t *testing.T) {
	tts := &echoTTS{held: newStage()}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut"}}, tts, 50, 0)

	say(o, 1, "alice", 10)
	<-tts.held.entered
	say(o, 2, "bob", 3)   // 60 ms
	say(o, 3, "carol", 3) // 60 ms: 120 ms together, over the 100 ms of a turn
	close(tts.held.release)

	assert.Equal(t, "réponse 1", nextPlayed(t, plays).text)
}

// A timing changed while a reply waits applies to that reply.
func TestTheTimingsApplyWhileAReplyWaits(t *testing.T) {
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "ça va"}}, &echoTTS{}, 0, 60000)
	o.sessions["g1"].lastReplyEnd = time.Now()

	say(o, 1, "alice", 10)
	select {
	case p := <-plays:
		t.Fatalf("%q played within the cooldown", p.text)
	case <-time.After(400 * time.Millisecond):
	}
	live := config.DefaultConfig()
	live.Voice.ReplyGapMs, live.Voice.ReplyCooldownMs = 0, 0
	o.configRuntime.Store(live)

	assert.Equal(t, "réponse 1", nextPlayed(t, plays).text)
}

// When speech synthesis fails, the text sent instead counts as the reply for the cooldown.
func TestATextFallbackStartsTheCooldown(t *testing.T) {
	tts := &echoTTS{failFirst: true}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "ça va"}}, tts, 0, 600)

	say(o, 1, "alice", 10)
	eventually := time.Now().Add(3 * time.Second)
	for {
		tts.mu.Lock()
		failed := !tts.failedAt.IsZero()
		tts.mu.Unlock()
		if failed {
			break
		}
		require.True(t, time.Now().Before(eventually), "speech synthesis was never tried")
		time.Sleep(10 * time.Millisecond)
	}
	listening(t, o)
	say(o, 2, "bob", 10)

	p := nextPlayed(t, plays)
	require.Equal(t, "réponse 2", p.text)
	tts.mu.Lock()
	failedAt := tts.failedAt
	tts.mu.Unlock()
	assert.GreaterOrEqual(t, p.at.Sub(failedAt), 550*time.Millisecond)
}

// Two people each say a whole turn while a reply is prepared: one reply answers them both.
func TestTwoTurnsSpokenOverAReplyGetOneAnswer(t *testing.T) {
	tts := &echoTTS{held: newStage()}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "moi aussi", "et moi"}}, tts, 50, 0)

	say(o, 1, "alice", 10)
	<-tts.held.entered
	say(o, 2, "bob", 10)
	say(o, 3, "carol", 10)
	close(tts.held.release)

	assert.Equal(t, "réponse 3", nextPlayed(t, plays).text)
	select {
	case p := <-plays:
		t.Fatalf("%q played too", p.text)
	case <-time.After(300 * time.Millisecond):
	}
	historyBecomes(t, o, []string{"salut", "moi aussi", "et moi", "réponse 3"})
}

// A reply people talked over is not posted as text when its speech synthesis fails.
func TestAFailedReplyPeopleTalkedOverIsNotPosted(t *testing.T) {
	tts := &echoTTS{held: newStage(), failFirst: true}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "attends"}}, tts, 50, 0)
	posted := o.manager.client.Rest.(*recordingRest)

	say(o, 1, "alice", 10)
	<-tts.held.entered
	say(o, 2, "bob", 10)
	close(tts.held.release)

	assert.Equal(t, "réponse 2", nextPlayed(t, plays).text)
	historyBecomes(t, o, []string{"salut", "attends", "réponse 2"})
	assert.Empty(t, posted.posted)
}

// When speech synthesis fails and no text is posted instead, nothing counts as said.
func TestAReplyNeitherSpokenNorPostedIsNotRemembered(t *testing.T) {
	tts := &echoTTS{failFirst: true}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "ça va"}}, tts, 0, 60000)
	o.config.TTS.FallbackToText = false

	say(o, 1, "alice", 10)
	for deadline := time.Now().Add(3 * time.Second); ; {
		tts.mu.Lock()
		failed := !tts.failedAt.IsZero()
		tts.mu.Unlock()
		if failed {
			break
		}
		require.True(t, time.Now().Before(deadline), "speech synthesis was never tried")
		time.Sleep(10 * time.Millisecond)
	}
	listening(t, o)
	say(o, 2, "bob", 10)

	assert.Equal(t, "réponse 2", nextPlayed(t, plays).text, "held by a cooldown from a reply nobody got")
	assert.NotContains(t, historyTexts(o), "réponse 1")
}

// A reply whose playback fails, with no text posted instead, reached nobody: it is not
// remembered and starts no cooldown.
func TestAReplyThatFailsToPlayIsNotSaid(t *testing.T) {
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut", "ça va"}}, &echoTTS{}, 0, 60000)
	o.config.TTS.FallbackToText = false
	play := o.playAudio
	failed := make(chan struct{})
	var once sync.Once
	o.playAudio = func(ctx context.Context, guildID string, pcm []byte, sampleRate int) error {
		first := false
		once.Do(func() { first = true })
		if first {
			close(failed)
			return errors.New("no voice connection")
		}
		return play(ctx, guildID, pcm, sampleRate)
	}

	say(o, 1, "alice", 10)
	select {
	case <-failed:
	case <-time.After(3 * time.Second):
		t.Fatal("the first reply was never played")
	}
	listening(t, o)
	say(o, 2, "bob", 10)

	assert.Equal(t, "réponse 2", nextPlayed(t, plays).text, "held by a cooldown from a reply nobody got")
	historyBecomes(t, o, []string{"salut", "ça va", "réponse 2"})
}

// A leave ends the turn under way: its reply is not played afterwards.
func TestALeaveEndsTheTurnUnderWay(t *testing.T) {
	tts := &echoTTS{held: newStage()}
	o, plays := orchestratorReplying(t, &scriptedSTT{texts: []string{"salut"}}, tts, 0, 0)

	say(o, 1, "alice", 10)
	<-tts.held.entered
	o.handleLeave("g1")
	close(tts.held.release)

	select {
	case p := <-plays:
		t.Fatalf("%q played after the leave", p.text)
	case <-time.After(400 * time.Millisecond):
	}
}

// An emoji-only reply people talked over is dropped like any other, from the history too.
func TestAnEmojiReplyPeopleTalkedOverIsNotRemembered(t *testing.T) {
	stt := &scriptedSTT{texts: []string{"salut", "attends"}, held: newStage()}
	o, plays := orchestratorReplying(t, stt, &echoTTS{}, 50, 0)
	o.aiService = &numberedChat{replies: []string{"😂"}}

	say(o, 1, "alice", 10)
	<-stt.held.entered
	say(o, 2, "bob", 10)
	close(stt.held.release)

	assert.Equal(t, "réponse 2", nextPlayed(t, plays).text)
	historyBecomes(t, o, []string{"salut", "attends", "réponse 2"})
}

// A leave ends the turn under way at any step: whatever that step then fails with, the turn
// posts nothing into a session joined after it and leaves its state and cooldown alone.
func TestATurnEndedByALeaveLeavesTheNextSessionAlone(t *testing.T) {
	for _, step := range []string{"transcription", "model", "empty answer", "speech synthesis", "playback"} {
		t.Run(step, func(t *testing.T) {
			stt := &scriptedSTT{texts: []string{"salut"}}
			chat := &numberedChat{}
			tts := &echoTTS{}
			o, _ := orchestratorReplying(t, stt, tts, 0, 0)
			o.aiService = chat
			posted := o.manager.client.Rest.(*recordingRest)
			held := newStage()
			switch step {
			case "transcription":
				stt.held, stt.err = held, ErrSTTUnavailable
			case "model":
				chat.held, chat.err = held, errors.New("model down")
			case "empty answer":
				chat.held, chat.replies = held, []string{""}
			case "speech synthesis":
				tts.held, tts.failFirst = held, true
			case "playback":
				o.playAudio = func(ctx context.Context, guildID string, pcm []byte, sampleRate int) error {
					held.hold()
					return errors.New("voice connection closed")
				}
			}

			say(o, 1, "alice", 10)
			select {
			case <-held.entered:
			case <-time.After(3 * time.Second):
				t.Fatalf("the turn never reached its %s", step)
			}
			o.handleLeave("g1")
			o.sessionsMu.Lock()
			next := o.newConversation("g1", "111")
			next.State = StateThinking // preparing its own first reply
			o.sessions["g1"] = next
			o.sessionsMu.Unlock()
			close(held.release)
			time.Sleep(200 * time.Millisecond)

			assert.Empty(t, posted.posted, "the old turn posted into the new session")
			next.mu.Lock()
			defer next.mu.Unlock()
			assert.True(t, next.lastReplyEnd.IsZero(), "the new session got the old reply's cooldown")
			assert.Equal(t, StateThinking, next.State, "the old turn changed the new session's state")
		})
	}
}
