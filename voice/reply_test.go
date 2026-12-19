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
}

func (s *scriptedSTT) Transcribe(ctx context.Context, audio []byte) (string, error) {
	s.held.hold()
	s.mu.Lock()
	defer s.mu.Unlock()
	text := s.texts[s.calls%len(s.texts)]
	s.calls++
	return text, nil
}
func (s *scriptedSTT) Close() error { return nil }

// numberedChat answers "réponse 1", "réponse 2"...
type numberedChat struct {
	mu    sync.Mutex
	turns int
}

func (c *numberedChat) Chat(ctx context.Context, req *ai.ChatRequest) (*ai.ChatResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turns++
	return &ai.ChatResponse{Content: fmt.Sprintf("réponse %d", c.turns)}, nil
}

// echoTTS "says" a text as the text's own bytes, so that playback tells which reply played.
type echoTTS struct{ held *stage }

func (e *echoTTS) StreamStreaming(ctx context.Context, req *TTSRequest) (<-chan StreamChunk, error) {
	return nil, errors.New("replies are generated whole")
}
func (e *echoTTS) Generate(ctx context.Context, req *TTSRequest) ([]byte, error) {
	e.held.hold()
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
	assert.GreaterOrEqual(t, p.at.Sub(hm), 250*time.Millisecond, "played before the channel was quiet")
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
			assert.Equal(t, []string{"salut", "et toi", "réponse 2"}, historyTexts(o))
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
