package handlers

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"go.uber.org/zap"

	"polynux/disgoroq/ai"
	"polynux/disgoroq/config"
	appcontext "polynux/disgoroq/context"
	"polynux/disgoroq/database"
	"polynux/disgoroq/emoji"
	"polynux/disgoroq/logger"
	"polynux/disgoroq/medialibrary"
	"polynux/disgoroq/memory"
	"polynux/disgoroq/triggerwords"
	"polynux/disgoroq/utils"
)

type MessageHandler struct {
	client         *bot.Client
	aiservice      *ai.Service
	repo           *database.Repository
	contextBuilder *ai.ContextBuilder
	memoryService  memory.Service
	mediaLibrary   *medialibrary.Service
	emojiManager   *emoji.Manager
	runtime        *config.Runtime
	replySlots     chan struct{}
	replyLocks     sync.Map // per channel: one reply generated at a time
	rateLimitLocks sync.Map // per guild: the rate-limit check and update are atomic
	replySpeaker   ReplySpeaker
}

// ReplySpeaker says a typed reply aloud when its channel belongs to a voice session
// (voice.Orchestrator).
type ReplySpeaker interface {
	SpeakReply(ctx context.Context, guildID, channelID, text string)
}

const maxConcurrentMessageReplies = 4

func NewMessageHandler(client *bot.Client, aiService *ai.Service, repo *database.Repository, memoryService memory.Service, emojiManager *emoji.Manager, cfgRuntime *config.Runtime) *MessageHandler {
	return &MessageHandler{
		client:         client,
		aiservice:      aiService,
		repo:           repo,
		contextBuilder: ai.NewContextBuilder(client, aiService),
		memoryService:  memoryService,
		emojiManager:   emojiManager,
		runtime:        cfgRuntime,
		replySlots:     make(chan struct{}, maxConcurrentMessageReplies),
	}
}

func (h *MessageHandler) currentDefaultPrompt() string {
	return h.runtime.Current().Bot.DefaultPrompt
}

func (h *MessageHandler) currentTriggerWords() []string {
	return triggerwords.NormalizeAll(h.runtime.Current().Bot.TriggerWords)
}

func (h *MessageHandler) currentVotesConfig() config.VotesConfig {
	return h.runtime.Current().Votes
}

// SetReplySpeaker has AI replies said aloud in the voice session their channel belongs to.
func (h *MessageHandler) SetReplySpeaker(speaker ReplySpeaker) {
	h.replySpeaker = speaker
}

// SetMediaLibrary attaches the media library service used for asynchronous live indexing.
func (h *MessageHandler) SetMediaLibrary(ml *medialibrary.Service) {
	h.mediaLibrary = ml
}

func (h *MessageHandler) isChannelIgnored(ctx context.Context, client *bot.Client, guildID string, channelID snowflake.ID) bool {
	if client == nil {
		client = h.client
	}
	var caches cache.ChannelCache
	if client != nil {
		caches = client.Caches
	}
	ignored, err := database.IsChannelOrParentIgnored(ctx, caches, h.repo, guildID, channelID)
	if err != nil {
		logger.Warn("Failed to read ignored channels; treating channel as not ignored",
			zap.String("guild_id", guildID), zap.String("channel_id", channelID.String()), zap.Error(err))
	}
	return ignored
}

func (h *MessageHandler) HandleMessageCreate(e *events.MessageCreate) {
	client := e.Client()
	m := e.Message

	// Cache before reply work starts so a subsequent history fetch can see this
	// message. Keep this gateway work bounded because the cache write is needed
	// for message ordering, while REST and AI work are not.
	cacheCtx, cacheCancel := context.WithTimeout(context.Background(), 2*time.Second)

	// Ignored channels are invisible to the bot, its own messages included.
	if m.GuildID != nil && h.isChannelIgnored(cacheCtx, client, m.GuildID.String(), m.ChannelID) {
		cacheCancel()
		return
	}

	h.cacheMessage(cacheCtx, m)

	if m.Author.ID == client.ID() {
		cacheCancel()
		return
	}

	if m.GuildID != nil {
		_ = h.repo.SetChannelLastMessage(cacheCtx, m.GuildID.String(), m.ChannelID.String(), time.Now().Unix())
	}
	cacheCancel()

	// Update media library asynchronously from human guild messages without blocking replies.
	if h.mediaLibrary != nil && m.GuildID != nil && !m.Author.Bot && m.WebhookID == nil {
		h.mediaLibrary.EnqueueMessage(m)
	}

	// Buffer ALL messages for memory processing (non-blocking) - do this first!
	if h.memoryService != nil && m.GuildID != nil {
		message := m
		go func() {
			ctx := context.Background()
			// Respect per-guild memory opt-out
			if !h.repo.GetMemoryEnabled(ctx, message.GuildID.String()) {
				return
			}
			authorName := message.Author.Username
			if message.Member != nil && message.Member.Nick != nil && *message.Member.Nick != "" {
				authorName = *message.Member.Nick
			}
			input := memory.BufferMessageInput{
				UserID:           message.Author.ID.String(),
				GuildID:          message.GuildID.String(),
				ChannelID:        message.ChannelID.String(),
				DiscordMessageID: message.ID.String(),
				AuthorName:       authorName,
				Content:          message.Content,
				Timestamp:        message.CreatedAt,
			}
			if err := h.memoryService.BufferMessage(ctx, input); err != nil {
				logger.Warn("Failed to buffer message for memory",
					zap.String("user_id", m.Author.ID.String()),
					zap.String("guild_id", m.GuildID.String()),
					zap.Error(err))
			}
		}()
	}

	// Deciding whether to reply is short (DB reads, one REST call); only an
	// actual reply takes the channel lock and a reply slot.
	go func() {
		// disgo only recovers panics in inline listeners.
		defer recoverListenerPanic("message reply")
		h.handleMessageReply(client, m)
	}()
}

func recoverListenerPanic(what string) {
	if r := recover(); r != nil {
		logger.Error("Recovered panic in background handler",
			zap.String("handler", what), zap.Any("panic", r))
	}
}

// skipCompletionTarget reports whether completion mode must not answer m:
// another bot or a webhook wrote it. Chat mode keeps its current behaviour.
func (h *MessageHandler) skipCompletionTarget(m discord.Message) bool {
	return h.aiservice != nil && h.aiservice.CompletionModeEnabled() && (m.Author.Bot || m.WebhookID != nil)
}

func (h *MessageHandler) tryAcquireReplySlot() bool {
	select {
	case h.replySlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (h *MessageHandler) handleMessageReply(client *bot.Client, m discord.Message) {
	if h.skipCompletionTarget(m) {
		logger.Debug("Completion mode ignores bot or webhook messages",
			zap.String("message_id", m.ID.String()),
			zap.String("author_id", m.Author.ID.String()))
		return
	}
	decideCtx, decideCancel := appcontext.Message()
	defer decideCancel()
	ctx := decideCtx

	explicitTrigger := h.isExplicitTrigger(ctx, &m, client.ID())

	threshold := h.repo.GetThreshold(ctx, m.GuildID.String())
	thresholdSexe := h.repo.GetThresholdSexe(ctx, m.GuildID.String())

	randFloat := rand.Float32()
	if randFloat < float32(thresholdSexe) && !explicitTrigger {
		if rand.Float32() < 0.5 {
			_ = h.createMessage(m.ChannelID, discord.MessageCreate{Content: "(et je parle de sexe evidemment)"})
			return
		} else {
			_ = h.createMessage(m.ChannelID, discord.MessageCreate{Content: "malin ça, j'ai la barre maintenant"})
			return
		}
	}

	randFloat = rand.Float32()
	if randFloat > float32(threshold) && !explicitTrigger {
		return
	}

	state := h.repo.GetState(ctx, m.GuildID.String())
	if state == "off" {
		return
	}

	channelLock := h.lockFor(&h.replyLocks, m.ChannelID.String())
	channelLock.Lock()
	defer channelLock.Unlock()
	if !h.tryAcquireReplySlot() {
		logger.Warn("Skipping message reply because all reply workers are busy",
			zap.String("channel_id", m.ChannelID.String()),
			zap.String("message_id", m.ID.String()))
		return
	}
	defer func() { <-h.replySlots }()

	// The wait for the channel lock must not eat the reply's time budget.
	replyCtx, replyCancel := appcontext.Message()
	defer replyCancel()
	ctx = replyCtx

	// Checked after taking a slot so a dropped reply doesn't use the window.
	if !h.passRateLimit(ctx, m.GuildID.String(), explicitTrigger) {
		return
	}

	botMember, err := client.Rest.GetMember(*m.GuildID, client.ID(), rest.WithCtx(ctx))
	if err != nil {
		logger.Error("Failed to get bot member",
			zap.String("guild_id", m.GuildID.String()),
			zap.Error(err))
		return
	}

	client.Rest.SendTyping(m.ChannelID, rest.WithCtx(ctx))

	messageCount := h.repo.GetMessagesCount(ctx, m.GuildID.String())
	messages, err := h.getMessages(ctx, m.ChannelID, m.GuildID.String(), messageCount, &m)
	if err != nil {
		logger.Error("Error getting messages", zap.Error(err))
		return
	}

	buildCtx, buildCancel := appcontext.AI()
	defer buildCancel()

	processedMessage, err := h.contextBuilder.BuildContext(buildCtx, messages, *m.GuildID, client.ID())
	if err != nil {
		logger.Error("Error building context", zap.Error(err))
		return
	}

	temperature := h.repo.GetTemperature(ctx, m.GuildID.String())

	// Build memory context if available
	var memoryContext string
	if h.memoryService != nil && h.repo.GetMemoryEnabled(ctx, m.GuildID.String()) {
		memoryCtx, err := h.memoryService.GetMemoryContext(ctx, m.Author.ID.String(), m.GuildID.String(), m.Content)
		if err == nil && memoryCtx != nil && len(memoryCtx.Summaries) > 0 {
			memoryContext = "\n\n**Contexte de conversation:**\n"
			for i, summary := range memoryCtx.Summaries {
				if i < 2 { // Limit to top 2 summaries
					memoryContext += fmt.Sprintf("- %s\n", summary.Content)
				}
			}
			if memoryCtx.ConfidenceScore > 0.7 {
				memoryContext += "(contexte pertinent pour cette conversation)"
			}
			// Log to console only in debug mode
			if logger.IsDebugMode() {
				logger.Debug("Using memory summaries for response",
					zap.String("user_id", m.Author.ID.String()),
					zap.String("guild_id", m.GuildID.String()),
					zap.Int("summary_count", len(memoryCtx.Summaries)),
					zap.Float64("confidence", memoryCtx.ConfidenceScore))
			}
		} else if logger.IsDebugMode() {
			logger.Debug("No memory summaries available for response",
				zap.String("user_id", m.Author.ID.String()),
				zap.String("guild_id", m.GuildID.String()))
		}
	}

	botNick := ""
	if botMember.Nick != nil {
		botNick = *botMember.Nick
	}
	if botNick == "" {
		botNick = botMember.User.Username
	}

	instructions := h.GetDefaultPrompt(botNick)
	instructions += memoryContext

	if prompt, ok := h.repo.GetPrompt(ctx, m.GuildID.String()); ok {
		instructions = prompt
	}
	if h.emojiManager != nil {
		instructions += h.emojiManager.GuildEmojiPrompt(m.GuildID.String(), 50)
	}

	// Mark the exact message the bot must answer so it does not respond to
	// every topic present in the channel history, and keep the reply tight.
	{
		targetAuthor := m.Author.Username
		if m.Member != nil && m.Member.Nick != nil && *m.Member.Nick != "" {
			targetAuthor = *m.Member.Nick
		}
		targetContent := emoji.NormalizeDiscordEmojiShortcodes(m.Content)
		instructions += fmt.Sprintf("\n\nMESSAGE CIBLE (réponds uniquement à ce message) : %s : %s", targetAuthor, targetContent)
		instructions += "\n\nRÈGLES DE RÉPONSE (obligatoires) :"
		instructions += "\n- Tu réponds UNIQUEMENT au message ci-dessus, à son seul auteur. Tout le reste de l'historique est du BRUIT DE FOND : ne le mentionne JAMAIS, ne résume pas le salon, ne raconte pas ce que les autres ont fait ou dit."
		instructions += "\n- Interdiction de citer d'autres personnes que l'auteur du message cible."
		instructions += "\n- Une seule réponse, UN SEUL sujet : pas de liste à puces, pas de titres, pas de saut de ligne, jamais plusieurs idées à la suite."
		instructions += "\n- Varie la longueur : parfois 3-4 mots, parfois une phrase courte, rarement deux phrases."
	}

	client.Rest.SendTyping(m.ChannelID, rest.WithCtx(ctx))

	// Start AI call with comprehensive logging and retry/fallback support
	logger.Debug("Starting AI chat request",
		zap.String("guild_id", m.GuildID.String()),
		zap.String("channel_id", m.ChannelID.String()),
		zap.String("user_id", m.Author.ID.String()),
		zap.Int("message_count", len(processedMessage.Messages)),
		zap.Int("image_count", len(processedMessage.Images)))

	chatCtx, chatCancel := appcontext.AI()
	defer chatCancel()

	response, err := h.aiservice.Chat(chatCtx, &ai.ChatRequest{
		SystemPrompt:    instructions,
		Messages:        processedMessage.Messages,
		Images:          processedMessage.Images,
		Temperature:     temperature,
		MaxTokens:       database.DefaultMaxTokens,
		BotName:         botNick,
		BotID:           client.ID().String(),
		GuildID:         m.GuildID.String(),
		ChannelID:       m.ChannelID.String(),
		TargetMessageID: m.ID.String(),
		TargetFromBot:   m.Author.Bot || m.WebhookID != nil,
		SessionID:       chatSessionID(m.GuildID, m.ChannelID),
	})

	reference := &discord.MessageReference{
		MessageID: &m.ID,
		ChannelID: &m.ChannelID,
		GuildID:   m.GuildID,
	}

	if err != nil {
		// Enhanced error handling with user-friendly messages
		logger.Error("AI chat failed after all retries and fallbacks",
			zap.Error(err),
			zap.String("guild_id", m.GuildID.String()),
			zap.String("user_id", m.Author.ID.String()))

		// Send user-friendly error message
		errorMsg := "Désolé, j'ai des soucis techniques là... 🤖💀"
		if h.aiservice.IsFallbackAvailable() {
			errorMsg = "Désolé, tous mes systèmes sont en rade... 🤖💀"
		}

		_ = h.createMessage(m.ChannelID, discord.MessageCreate{
			Content:          errorMsg,
			MessageReference: reference,
		})
		return
	}

	// Validate response before sending
	if response.Content == "" {
		if h.aiservice.IsCompletionMode(response) {
			logger.Info("Ollama completion returned an empty response; staying silent",
				zap.String("guild_id", m.GuildID.String()),
				zap.String("user_id", m.Author.ID.String()))
			return
		}
		logger.Error("Received empty response from AI service",
			zap.String("guild_id", m.GuildID.String()),
			zap.String("user_id", m.Author.ID.String()))

		_ = h.createMessage(m.ChannelID, discord.MessageCreate{
			Content:          "Euh... j'ai perdu mes mots là 😅",
			MessageReference: reference,
		})
		return
	}

	response.Content = h.postProcessReply(response.Content, response.MediaURL, m.GuildID.String())

	if response.Content == "" {
		if h.aiservice.IsCompletionMode(response) {
			logger.Info("Ollama completion response became empty after post-processing; staying silent",
				zap.String("guild_id", m.GuildID.String()),
				zap.String("user_id", m.Author.ID.String()))
			return
		}
		logger.Error("AI response became empty after post-processing",
			zap.String("guild_id", m.GuildID.String()),
			zap.String("user_id", m.Author.ID.String()))
		_ = h.createMessage(m.ChannelID, discord.MessageCreate{
			Content:          "Euh... j'ai perdu mes mots là 😅",
			MessageReference: reference,
		})
		return
	}

	providerName := response.Provider
	if providerName == "" {
		providerName = h.aiservice.Name()
	}

	// Log successful response after post-processing so the payload reflects what is sent.
	logger.Info("AI response successful",
		zap.String("guild_id", m.GuildID.String()),
		zap.String("user_id", m.Author.ID.String()),
		zap.String("provider", providerName),
		zap.Int("response_length", len(response.Content)),
		zap.Int("tokens_used", response.TokensUsed))

	createdMessage, err := h.createMessageWithResult(m.ChannelID, discord.MessageCreate{
		Content:          response.Content,
		MessageReference: reference,
		AllowedMentions:  &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}},
	})
	if err != nil {
		logger.Error("Failed to send AI response",
			zap.String("guild_id", m.GuildID.String()),
			zap.String("user_id", m.Author.ID.String()),
			zap.String("provider", providerName),
			zap.Error(err))
		return
	}
	if h.replySpeaker != nil && m.GuildID != nil {
		go h.replySpeaker.SpeakReply(context.Background(), m.GuildID.String(), m.ChannelID.String(), response.Content)
	}
	votesCfg := h.currentVotesConfig()
	if votesCfg.Enabled && rand.Float64() < votesCfg.Probability && m.GuildID != nil && createdMessage != nil {
		go h.addReplyVoteReactions(*createdMessage, m, response, providerName)
	}
}

// postProcessReply normalizes reply text and converts emoji shortcodes without
// altering a media library URL appended to the reply.
func (h *MessageHandler) postProcessReply(content, mediaURL, guildID string) string {
	if mediaURL == "" {
		content = utils.NormalizeBotText(content)
		if h.emojiManager != nil {
			content = h.emojiManager.ConvertShortcodesToDiscordEmojis(content, guildID)
		}
		return content
	}
	textPart := stripTrailingMediaURL(content, mediaURL)
	textPart = utils.NormalizeBotText(textPart)
	if h.emojiManager != nil && textPart != "" {
		textPart = h.emojiManager.ConvertShortcodesToDiscordEmojis(textPart, guildID)
	}
	return ai.AssembleMediaReply(textPart, mediaURL)
}

func stripTrailingMediaURL(content, mediaURL string) string {
	if content == mediaURL {
		return ""
	}
	suffix := "\n" + mediaURL
	if strings.HasSuffix(content, suffix) {
		return strings.TrimSuffix(content, suffix)
	}
	return content
}

// passRateLimit applies the per-guild reply rate limit (explicit triggers
// bypass it) and records the reply time, atomically per guild.
func (h *MessageHandler) passRateLimit(ctx context.Context, guildID string, explicitTrigger bool) bool {
	lock := h.lockFor(&h.rateLimitLocks, guildID)
	lock.Lock()
	defer lock.Unlock()
	now := time.Now().Unix()
	lastMessageTime := h.repo.GetLastMessage(ctx, guildID)
	if lastMessageTime > 0 && !explicitTrigger && now-lastMessageTime < database.DefaultRateLimit {
		return false
	}
	_ = h.repo.SetLastMessage(ctx, guildID, now)
	return true
}

func (h *MessageHandler) lockFor(locks *sync.Map, key string) *sync.Mutex {
	lock, _ := locks.LoadOrStore(key, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (h *MessageHandler) HandleMessageUpdate(e *events.MessageUpdate) {
	msg := normalizeEventMessage(e.GenericMessage)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if msg.GuildID != nil && h.isChannelIgnored(ctx, h.client, msg.GuildID.String(), msg.ChannelID) {
		return
	}
	h.cacheMessage(ctx, msg)
	if h.mediaLibrary != nil && msg.GuildID != nil && !msg.Author.Bot && msg.WebhookID == nil && len(msg.Embeds) > 0 {
		h.mediaLibrary.EnqueueMessageUpdate(msg)
	}
}

func (h *MessageHandler) HandleMessageDelete(e *events.MessageDelete) {
	guildID := ""
	if e.GuildID != nil {
		guildID = e.GuildID.String()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if guildID != "" && h.isChannelIgnored(ctx, h.client, guildID, e.ChannelID) {
		return
	}
	if err := h.repo.MarkDiscordMessageDeleted(
		ctx,
		e.MessageID.String(),
		e.ChannelID.String(),
		guildID,
		time.Now(),
	); err != nil {
		logger.Warn("Failed to tombstone deleted Discord message",
			zap.String("message_id", e.MessageID.String()),
			zap.String("channel_id", e.ChannelID.String()),
			zap.String("guild_id", guildID),
			zap.Error(err))
	}
}

func (h *MessageHandler) createMessage(channelID snowflake.ID, message discord.MessageCreate) error {
	_, err := h.createMessageWithResult(channelID, message)
	return err
}

func (h *MessageHandler) createMessageWithResult(channelID snowflake.ID, message discord.MessageCreate) (*discord.Message, error) {
	sendCtx, sendCancel := appcontext.Message()
	defer sendCancel()

	createdMessage, err := h.client.Rest.CreateMessage(channelID, message, rest.WithCtx(sendCtx))
	if err != nil {
		return nil, err
	}

	if createdMessage != nil {
		h.cacheMessage(context.Background(), *createdMessage)
	}
	return createdMessage, nil
}

func (h *MessageHandler) botMentioned(m *discord.Message, botID snowflake.ID) bool {
	for _, mention := range m.Mentions {
		if mention.ID == botID {
			return true
		}
	}
	return false
}

func (h *MessageHandler) isExplicitTrigger(ctx context.Context, m *discord.Message, botID snowflake.ID) bool {
	if h.botMentioned(m, botID) {
		return true
	}

	if m.GuildID == nil {
		return false
	}

	triggerWords := h.currentTriggerWords()
	if customTriggerWords, ok := h.repo.GetTriggerWords(ctx, m.GuildID.String()); ok {
		triggerWords = customTriggerWords
	}

	return triggerwords.Contains(m.Content, triggerWords)
}

func (h *MessageHandler) getMessages(ctx context.Context, channelID snowflake.ID, guildID string, num int, latest *discord.Message) ([]discord.Message, error) {
	cachedMessages, err := h.repo.GetRecentDiscordMessagesByChannel(ctx, channelID.String(), num)
	if err == nil {
		cachedMessages = ensureLatestMessage(cachedMessages, latest, num)
		if len(cachedMessages) >= num || h.repo.IsDiscordMessageHistoryExhausted(ctx, channelID.String()) {
			return cachedMessages, nil
		}
	} else {
		logger.Warn("Failed to read cached Discord messages",
			zap.String("channel_id", channelID.String()),
			zap.Error(err))
	}

	messages, exhausted, err := h.fetchMessagesFromDiscord(ctx, channelID, num)
	if err != nil {
		return nil, err
	}
	if err := h.repo.CacheDiscordMessages(ctx, messages); err != nil {
		logger.Warn("Failed to backfill Discord messages into cache",
			zap.String("channel_id", channelID.String()),
			zap.Error(err))
	}
	if err := h.repo.SetDiscordMessageHistoryExhausted(ctx, channelID.String(), guildID, exhausted); err != nil {
		logger.Warn("Failed to update Discord message cache state",
			zap.String("channel_id", channelID.String()),
			zap.Error(err))
	}
	return ensureLatestMessage(messages, latest, num), nil
}

func (h *MessageHandler) fetchMessagesFromDiscord(ctx context.Context, channelID snowflake.ID, num int) ([]discord.Message, bool, error) {
	if num <= 100 {
		messages, err := h.client.Rest.GetMessages(channelID, 0, 0, 0, num, rest.WithCtx(ctx))
		if err != nil {
			return nil, false, err
		}
		return messages, len(messages) < num, nil
	}

	messages := []discord.Message{}
	historyExhausted := false
	for num > 0 {
		toGet := min(100, num)
		var before snowflake.ID
		if len(messages) > 0 {
			before = messages[len(messages)-1].ID
		}
		newMessages, err := h.client.Rest.GetMessages(channelID, 0, before, 0, toGet, rest.WithCtx(ctx))
		if err != nil {
			return nil, false, err
		}
		messages = append(messages, newMessages...)
		if len(newMessages) < toGet {
			historyExhausted = true
			break
		}
		num -= toGet
	}
	return messages, historyExhausted, nil
}

func (h *MessageHandler) cacheMessage(ctx context.Context, message discord.Message) {
	if h.repo == nil || message.ID == 0 || message.ChannelID == 0 {
		return
	}

	if err := h.repo.CacheDiscordMessage(ctx, message); err != nil {
		guildID := ""
		if message.GuildID != nil {
			guildID = message.GuildID.String()
		}
		logger.Warn("Failed to cache Discord message",
			zap.String("message_id", message.ID.String()),
			zap.String("channel_id", message.ChannelID.String()),
			zap.String("guild_id", guildID),
			zap.Error(err))
	}
}

func ensureLatestMessage(messages []discord.Message, latest *discord.Message, limit int) []discord.Message {
	if latest == nil || latest.ID == 0 {
		return messages
	}
	if len(messages) > 0 && messages[0].ID == latest.ID {
		return messages
	}

	result := make([]discord.Message, 0, min(limit, len(messages)+1))
	result = append(result, *latest)
	for _, message := range messages {
		if message.ID == latest.ID {
			continue
		}
		if len(result) >= limit {
			break
		}
		result = append(result, message)
	}
	return result
}

func normalizeEventMessage(event *events.GenericMessage) discord.Message {
	message := event.Message
	if message.ID == 0 {
		message.ID = event.MessageID
	}
	if message.ChannelID == 0 {
		message.ChannelID = event.ChannelID
	}
	if message.GuildID == nil && event.GuildID != nil {
		guildID := *event.GuildID
		message.GuildID = &guildID
	}
	if message.CreatedAt.IsZero() && message.ID != 0 {
		message.CreatedAt = message.ID.Time()
	}
	return message
}

func chatSessionID(guildID *snowflake.ID, channelID snowflake.ID) string {
	if channelID == 0 {
		return ""
	}
	if guildID == nil || *guildID == 0 {
		return channelID.String()
	}
	return guildID.String() + ":" + channelID.String()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (h *MessageHandler) GetDefaultPrompt(botNick string) string {
	tmpl, err := template.New("prompt").Parse(h.currentDefaultPrompt())
	if err != nil {
		return fmt.Sprintf("yo, t'es %s, un pur bg du brainrot!", botNick)
	}

	var result strings.Builder
	data := map[string]string{"BotNick": botNick}
	if err := tmpl.Execute(&result, data); err != nil {
		return fmt.Sprintf("yo, t'es %s, un pur bg du brainrot!", botNick)
	}
	return result.String()
}
