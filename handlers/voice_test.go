package handlers

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	botgateway "github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"

	"polynux/disgoroq/ai"
	"polynux/disgoroq/config"
	"polynux/disgoroq/database"
	"polynux/disgoroq/utils"
	voicepkg "polynux/disgoroq/voice"
)

const (
	testGuild       = snowflake.ID(100)
	testBot         = snowflake.ID(1)
	testAutoJoin    = snowflake.ID(20)
	testOtherVoice  = snowflake.ID(30)
	testHuman       = snowflake.ID(500)
	testSecondHuman = snowflake.ID(501)
)

// fakeSocket is one voice socket disgo dialled. A read on it blocks like a quiet socket until
// it is closed or its read deadline passes.
type fakeSocket struct {
	mu        sync.Mutex
	deadline  time.Time
	closed    chan struct{}
	closeOnce sync.Once
	reads     atomic.Int32
}

func newFakeSocket() *fakeSocket { return &fakeSocket{closed: make(chan struct{})} }

func (s *fakeSocket) close() { s.closeOnce.Do(func() { close(s.closed) }) }

func (s *fakeSocket) read() (*voice.Packet, error) {
	s.reads.Add(1)
	s.mu.Lock()
	deadline := s.deadline
	s.mu.Unlock()
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-s.closed:
		return nil, fmt.Errorf("failed to read packet: %w", net.ErrClosed)
	case <-timeout:
		return nil, fmt.Errorf("failed to read packet: %w", os.ErrDeadlineExceeded)
	}
}

// fakeUDP is disgo's UDP connection: it reads and sets deadlines on the socket dialled last.
// disgo dials a new socket on every voice READY, and closes the old one only on some
// reconnect paths.
type fakeUDP struct {
	voice.UDPConn
	mu   sync.Mutex
	sock *fakeSocket
}

func newFakeUDP() *fakeUDP { return &fakeUDP{sock: newFakeSocket()} }

func (u *fakeUDP) socket() *fakeSocket {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.sock
}

func (u *fakeUDP) ReadPacket() (*voice.Packet, error) { return u.socket().read() }

func (u *fakeUDP) SetReadDeadline(t time.Time) error {
	sock := u.socket()
	sock.mu.Lock()
	defer sock.mu.Unlock()
	sock.deadline = t
	return nil
}

func (u *fakeUDP) Close() error {
	u.socket().close()
	return nil
}

// Redial is disgo dialling a fresh socket after a voice reconnect.
func (u *fakeUDP) Redial() *fakeSocket {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.sock = newFakeSocket()
	return u.sock
}

type readyGateway struct{ voice.Gateway }

func (readyGateway) Status() voice.Status { return voice.StatusReady }

// fakeConn opens like disgo's: Open returns once the voice server update has been handled,
// and that update only arrives through the gateway's event loop.
type fakeConn struct {
	voice.Conn
	manager    *fakeVoiceManager
	guildID    snowflake.ID
	refuse     bool
	asked      chan struct{} // closed once Open has asked Discord for the channel
	askOnce    sync.Once
	serverSeen chan struct{}
	serverOnce sync.Once
	closed     chan struct{}
	closeOnce  sync.Once
	udp        *fakeUDP
}

func (c *fakeConn) Open(ctx context.Context, _ snowflake.ID, _, _ bool) error {
	c.askOnce.Do(func() { close(c.asked) })
	if c.refuse {
		return errors.New("voice server refused")
	}
	select {
	case <-c.serverSeen:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *fakeConn) Close(context.Context) {
	c.closeOnce.Do(func() { close(c.closed) })
	_ = c.udp.Close()
	c.manager.RemoveConn(c.guildID)
}

func (c *fakeConn) Gateway() voice.Gateway                                  { return readyGateway{} }
func (c *fakeConn) UDP() voice.UDPConn                                      { return c.udp }
func (c *fakeConn) HandleVoiceStateUpdate(botgateway.EventVoiceStateUpdate) {}
func (c *fakeConn) HandleVoiceServerUpdate(botgateway.EventVoiceServerUpdate) {
	c.serverOnce.Do(func() { close(c.serverSeen) })
}

type fakeVoiceManager struct {
	mu      sync.Mutex
	refuse  bool
	conns   map[snowflake.ID]*fakeConn
	created []*fakeConn
}

func (m *fakeVoiceManager) HandleVoiceStateUpdate(botgateway.EventVoiceStateUpdate) {}

func (m *fakeVoiceManager) HandleVoiceServerUpdate(update botgateway.EventVoiceServerUpdate) {
	m.mu.Lock()
	conn := m.conns[update.GuildID]
	m.mu.Unlock()
	if conn != nil {
		conn.HandleVoiceServerUpdate(update)
	}
}

func (m *fakeVoiceManager) CreateConn(guildID snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if conn, ok := m.conns[guildID]; ok {
		return conn
	}
	conn := &fakeConn{
		manager: m, guildID: guildID, refuse: m.refuse,
		asked: make(chan struct{}), serverSeen: make(chan struct{}), closed: make(chan struct{}), udp: newFakeUDP(),
	}
	m.conns[guildID] = conn
	m.created = append(m.created, conn)
	return conn
}

func (m *fakeVoiceManager) GetConn(guildID snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if conn, ok := m.conns[guildID]; ok {
		return conn
	}
	return nil
}

func (m *fakeVoiceManager) Conns() iter.Seq[voice.Conn] { return func(func(voice.Conn) bool) {} }

func (m *fakeVoiceManager) RemoveConn(guildID snowflake.ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.conns, guildID)
}

func (m *fakeVoiceManager) Close(context.Context) {}

func (m *fakeVoiceManager) conn(t *testing.T, i int) *fakeConn {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.created) <= i {
		t.Fatalf("voice connection %d was never created (%d created)", i, len(m.created))
	}
	return m.created[i]
}

func (m *fakeVoiceManager) createdCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.created)
}

type noChannelsRest struct{ rest.Rest }

func (noChannelsRest) GetGuildChannels(snowflake.ID, ...rest.RequestOpt) ([]discord.GuildChannel, error) {
	return nil, nil
}

// voiceBot is a voice handler whose events are handled one at a time on a single goroutine,
// as disgo's gateway does: a handler that waits on a later event never sees it.
type voiceBot struct {
	handler *VoiceHandler
	client  *bot.Client
	orch    *voicepkg.Orchestrator
	voice   *fakeVoiceManager
	events  chan func()
}

func newVoiceBot(t *testing.T, refuse bool) *voiceBot {
	t.Helper()
	sqlDB, err := utils.OpenLocalDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenLocalDB() error = %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if _, err := sqlDB.Exec(`CREATE TABLE guild_settings (id INTEGER PRIMARY KEY, guild_id TEXT NOT NULL, name TEXT NOT NULL, value TEXT NOT NULL, UNIQUE(guild_id, name))`); err != nil {
		t.Fatalf("create guild_settings error = %v", err)
	}
	repo := database.NewRepositoryWithDB(sqlDB)
	ctx := context.Background()
	guild := testGuild.String()
	if err := repo.SetVoiceEnabled(ctx, guild, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetVoiceAutoJoin(ctx, guild, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetVoiceAutoJoinChannel(ctx, guild, testAutoJoin.String()); err != nil {
		t.Fatal(err)
	}

	caches := cache.New(cache.WithCaches(cache.FlagVoiceStates))
	caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: testBot}})
	fake := &fakeVoiceManager{refuse: refuse, conns: map[snowflake.ID]*fakeConn{}}
	client := &bot.Client{Caches: caches, Rest: noChannelsRest{}, VoiceManager: fake}
	orch := voicepkg.NewOrchestrator(voicepkg.OrchestratorConfig{
		Client: client, Repository: repo, AIService: &ai.Service{}, VoiceConfig: config.DefaultConfig().Voice,
	})

	vb := &voiceBot{
		handler: NewVoiceHandler(orch, repo, client),
		client:  client, orch: orch, voice: fake,
		events: make(chan func(), 16),
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case event := <-vb.events:
				event()
			case <-done:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(done)
		_ = orch.LeaveVoice(guild)
	})
	return vb
}

func (vb *voiceBot) voiceStateUpdate(user, from, to snowflake.ID) {
	state := func(channel snowflake.ID) discord.VoiceState {
		vs := discord.VoiceState{GuildID: testGuild, UserID: user}
		if channel != 0 {
			vs.ChannelID = &channel
		}
		return vs
	}
	e := &events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			GenericEvent: events.NewGenericEvent(vb.client, 0, 0),
			VoiceState:   state(to),
			Member:       discord.Member{User: discord.User{ID: user}},
		},
		OldVoiceState: state(from),
	}
	vb.events <- func() {
		// disgo's gateway handler updates the cache before it dispatches the event.
		if to == 0 {
			vb.client.Caches.RemoveVoiceState(testGuild, user)
		} else {
			vb.client.Caches.AddVoiceState(e.VoiceState)
		}
		vb.handler.HandleVoiceStateUpdate(e)
	}
}

// discordAnswersTheJoin sends the voice server update Discord sends once the bot has asked
// for a channel; it reaches the bot through the gateway's event loop like any event.
func (vb *voiceBot) discordAnswersTheJoin(t *testing.T) {
	t.Helper()
	eventually(t, "the bot asks Discord for the channel", func() bool { return vb.voice.createdCount() >= 1 })
	select {
	case <-vb.voice.conn(t, 0).asked:
	case <-time.After(3 * time.Second):
		t.Fatal("the bot never asked Discord for the channel")
	}
	endpoint := "voice.example:443"
	vb.events <- func() {
		vb.client.VoiceManager.HandleVoiceServerUpdate(botgateway.EventVoiceServerUpdate{
			Token: "token", GuildID: testGuild, Endpoint: &endpoint,
		})
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAutoJoinLeavesTheGatewayFreeForTheVoiceServerUpdate(t *testing.T) {
	vb := newVoiceBot(t, false)

	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)
	vb.discordAnswersTheJoin(t)

	eventually(t, "the bot is in the auto-join channel", func() bool {
		return vb.orch.IsConnected(testGuild.String())
	})
}

func TestVoiceEventsDuringAJoinAreHandledAndJoinOnce(t *testing.T) {
	vb := newVoiceBot(t, false)

	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)
	vb.voiceStateUpdate(testSecondHuman, 0, testAutoJoin)
	vb.discordAnswersTheJoin(t)

	eventually(t, "the bot is in the auto-join channel", func() bool {
		return vb.orch.IsConnected(testGuild.String())
	})
	if n := vb.voice.createdCount(); n != 1 {
		t.Fatalf("voice connections created = %d, want 1", n)
	}
}

func TestAFailedJoinLeavesTheVoiceChannel(t *testing.T) {
	vb := newVoiceBot(t, true)

	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)

	eventually(t, "the voice connection is created", func() bool { return vb.voice.createdCount() == 1 })
	select {
	case <-vb.voice.conn(t, 0).closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the refused connection was never closed, so the bot stays in the channel")
	}
	if vb.orch.IsConnected(testGuild.String()) {
		t.Fatal("the bot counts itself connected after a failed join")
	}
}

func joinedVoiceBot(t *testing.T) *voiceBot {
	t.Helper()
	vb := newVoiceBot(t, false)
	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)
	vb.discordAnswersTheJoin(t)
	eventually(t, "the bot is in the auto-join channel", func() bool {
		return vb.orch.IsConnected(testGuild.String())
	})
	return vb
}

func TestAMovedBotKeepsListeningInItsNewChannel(t *testing.T) {
	vb := joinedVoiceBot(t)
	udp := vb.voice.conn(t, 0).udp
	eventually(t, "the audio listener reads", func() bool { return udp.socket().reads.Load() >= 1 })

	// Someone drags the bot to another channel: Discord reports its new channel, and disgo
	// closes the voice socket and dials a new one.
	vb.voiceStateUpdate(testBot, testAutoJoin, testOtherVoice)
	_ = udp.Close()
	time.Sleep(50 * time.Millisecond)
	fresh := udp.Redial()

	eventually(t, "the bot's session follows it", func() bool {
		channel, ok := vb.orch.GetManager().ChannelID(testGuild.String())
		return ok && channel == testOtherVoice.String()
	})
	eventually(t, "the audio listener reads the new socket", func() bool { return fresh.reads.Load() >= 1 })
}

func TestTheListenerReadsASocketRedialedWithoutClosingTheOld(t *testing.T) {
	vb := joinedVoiceBot(t)
	udp := vb.voice.conn(t, 0).udp
	eventually(t, "the audio listener reads", func() bool { return udp.socket().reads.Load() >= 1 })

	fresh := udp.Redial()

	eventually(t, "the audio listener reads the new socket", func() bool { return fresh.reads.Load() >= 1 })
}

func TestALeaveDuringTheJoinIsNotLost(t *testing.T) {
	vb := newVoiceBot(t, false)
	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)
	eventually(t, "the bot asks Discord for the channel", func() bool { return vb.voice.createdCount() >= 1 })

	vb.voiceStateUpdate(testHuman, testAutoJoin, 0)
	vb.discordAnswersTheJoin(t)

	select {
	case <-vb.voice.conn(t, 0).closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the bot stays in the channel everyone left during its join")
	}
	eventually(t, "the bot counts itself out of voice", func() bool {
		return !vb.orch.IsConnected(testGuild.String())
	})
}

func TestALeaveCommandDuringTheJoinCancelsIt(t *testing.T) {
	vb := newVoiceBot(t, false)
	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)
	eventually(t, "the bot asks Discord for the channel", func() bool { return vb.voice.createdCount() >= 1 })

	if err := vb.orch.LeaveVoice(testGuild.String()); err != nil {
		t.Fatalf("LeaveVoice() during the join = %v", err)
	}

	select {
	case <-vb.voice.conn(t, 0).closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the join went on after /voice leave")
	}
	vb.discordAnswersTheJoin(t)
	time.Sleep(700 * time.Millisecond)
	if vb.orch.IsConnected(testGuild.String()) {
		t.Fatal("the bot joined after /voice leave")
	}
}

func TestTheAudioListenerStopsAfterALeave(t *testing.T) {
	vb := joinedVoiceBot(t)
	sock := vb.voice.conn(t, 0).udp.socket()
	eventually(t, "the audio listener reads", func() bool { return sock.reads.Load() >= 1 })

	if err := vb.orch.LeaveVoice(testGuild.String()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	before := sock.reads.Load()
	time.Sleep(800 * time.Millisecond)
	if after := sock.reads.Load(); after != before {
		t.Fatalf("the listener read the closed socket %d more times after the leave", after-before)
	}
}

// The join is registered before the event handler returns, so that a leave event right after
// it, before the join's goroutine runs, still cancels it.
func TestAJoinIsRegisteredBeforeItsEventIsHandled(t *testing.T) {
	vb := newVoiceBot(t, false)
	vb.voiceStateUpdate(testHuman, 0, testAutoJoin)
	registered := make(chan bool, 1)
	vb.events <- func() {
		_, joining := vb.orch.GetManager().TargetChannel(testGuild.String())
		registered <- joining
	}
	if !<-registered {
		t.Fatal("a leave handled right after the arrival would find no join to cancel")
	}
}

// A join while the bot is in voice is refused: switching would close the old connection on
// the caller's goroutine, the gateway's for the auto-join.
func TestAJoinWhileInVoiceIsRefused(t *testing.T) {
	vb := joinedVoiceBot(t)

	_, err := vb.orch.GetManager().BeginJoin(context.Background(), testGuild.String(), testOtherVoice.String(), "")

	if !errors.Is(err, voicepkg.ErrAlreadyConnected) {
		t.Fatalf("BeginJoin() while in voice = %v, want ErrAlreadyConnected", err)
	}
	if channel, _ := vb.orch.GetManager().ChannelID(testGuild.String()); channel != testAutoJoin.String() {
		t.Fatalf("the bot is in %s, want %s", channel, testAutoJoin)
	}
	select {
	case <-vb.voice.conn(t, 0).closed:
		t.Fatal("the connection was closed")
	default:
	}
}
