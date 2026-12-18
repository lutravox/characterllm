package commands

import (
	"context"
	"fmt"
	"strings"
	"time"

	"characterllm/internal/audit"
	"characterllm/internal/conversation"
	"characterllm/internal/llm"
	"characterllm/internal/logger"
	"characterllm/internal/responses"
	"characterllm/internal/session"

	"github.com/bwmarrin/discordgo"
)

type talkToCmd struct {
	session       *session.Manager
	llm           llm.LLMClient
	model         string
	audit         *audit.AuditLogger
	promptBuilder *conversation.PromptBuilder
	lock          func(guildID, threadID string) func()
}

// Definition returns the Discord application command definition for
// /talkto.
func (c *talkToCmd) Definition() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "talkto",
		Description: "Have the active character start a conversation with a server member.",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "user",
				Description:  "The member to address.",
				Required:     true,
				Autocomplete: true,
			},
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "prompt",
				Description:  "Optional guidance for what to say or how to talk to them.",
				Autocomplete: false,
			},
		},
	}
}

// Execute has the active character generate and post a message addressed to
// the chosen member, mentioning them so a bot target answers.
func (c *talkToCmd) Execute(ctx context.Context, s DiscordSession, i *discordgo.InteractionCreate) error {
	opt := i.ApplicationCommandData().GetOption("user")
	if opt == nil {
		return nil
	}
	rawTarget := opt.StringValue()
	guidance := ""
	if prompt := i.ApplicationCommandData().GetOption("prompt"); prompt != nil {
		guidance = strings.TrimSpace(prompt.StringValue())
	}

	details, err := c.session.GetCharacterDetails(ctx, i.GuildID)
	if err != nil {
		logger.FromContext(ctx).Error("failed to get active character", "error", err)
	}
	if details == nil || details.CharacterID == "" {
		s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: responses.General.NoCharacterSet},
		})
		return nil
	}

	// The option autocompletes user IDs but accepts free text, so a typed
	// name is matched against the guild's members; an unmatched name is an
	// error rather than a message to a mention that resolves to nothing.
	targetID, targetName, ok := c.resolveTarget(ctx, s, i.GuildID, rawTarget)
	if !ok {
		s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: responses.TalkTo.UnknownUser},
		})
		return nil
	}

	if err := c.session.EnsureDefaultThread(ctx, i.GuildID, details.CharacterID); err != nil {
		logger.FromContext(ctx).Warn("failed to ensure default thread", "error", err)
	}
	threadID := details.ActiveThreadID
	if resolved, err := c.session.GetActiveThreadID(ctx, i.GuildID, details.CharacterID); err == nil && resolved != "" {
		threadID = resolved
	}
	defer c.lock(i.GuildID, threadID)()

	cue := buildTalkToCue(targetName, guidance)
	// Store the cue before assembly, like a chat turn stores its incoming
	// message: the prompt builder reads the history preceding the newest row.
	if err := c.session.SaveMessage(ctx, i.GuildID, threadID, llm.RoleUser, cue); err != nil {
		logger.FromContext(ctx).Error("failed to save talkto cue", "error", err)
	}
	if err := c.session.TouchThread(ctx, i.GuildID, details.CharacterID, threadID); err != nil {
		logger.FromContext(ctx).Warn("failed to touch thread", "error", err)
	}
	userMsg := llm.TextMessage(llm.RoleUser, cue)
	userTokens := c.llm.EstimateTokens(ctx, []llm.Message{userMsg})
	messages, _, err := c.promptBuilder.Build(ctx, i.GuildID, threadID, details, userMsg, userTokens)
	if err != nil {
		logger.FromContext(ctx).Error("failed to assemble talkto prompt", "error", err)
		s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: responses.TalkTo.Failed},
		})
		return err
	}

	// Acknowledge immediately: the initial interaction response must arrive
	// within 3 seconds, far less than generation takes. The deferred
	// placeholder is deleted once the opener is posted.
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	}); err != nil {
		logger.FromContext(ctx).Error("failed to defer the talkto interaction", "error", err)
		return err
	}

	start := time.Now()
	fullResponse, reasoning, err := c.llm.GenerateResponse(ctx, messages, c.model)
	latency := time.Since(start)
	if err != nil {
		logger.FromContext(ctx).Error("talkto generation failed", "error", err)
		c.logAudit(ctx, i.GuildID, threadID, details.CharacterID, cue, messages, fullResponse, reasoning, latency)
		s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: strPtr(responses.TalkTo.Failed)})
		return err
	}

	// Post the opener as a fresh channel message: the mention must ride in
	// the message's MESSAGE_CREATE. Editing the deferred response instead
	// delivers only an empty create to other bots, the content arriving in a
	// MESSAGE_UPDATE they do not process.
	content := fmt.Sprintf("<@%s> %s", targetID, strings.TrimSpace(fullResponse))
	if _, err := s.ChannelMessageSend(i.ChannelID, content); err != nil {
		logger.FromContext(ctx).Error("failed to post talkto message", "error", err)
		s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: strPtr(responses.TalkTo.Failed)})
		return err
	}
	if err := s.InteractionResponseDelete(i.Interaction); err != nil {
		logger.FromContext(ctx).Warn("failed to delete the talkto placeholder message", "error", err)
	}
	// Store the generated message without the mention prefix: the prefix is
	// posting glue, and history rows carrying <@…> tokens teach the model to
	// write mentions of its own in later messages.
	if err := c.session.SaveMessage(ctx, i.GuildID, threadID, llm.RoleAssistant, strings.TrimSpace(fullResponse)); err != nil {
		logger.FromContext(ctx).Error("failed to save talkto message", "error", err)
	}
	c.logAudit(ctx, i.GuildID, threadID, details.CharacterID, cue, messages, fullResponse, reasoning, latency)
	return nil
}

// resolveTarget maps the option value to a (user ID, display name) pair: a
// snowflake goes straight to the member endpoint (a failed lookup keeps the
// raw ID, which still mentions when valid), while free text is matched
// case-insensitively against the guild's members' display names and
// usernames, with and without the autocomplete's " (bot)" suffix. It reports
// false when nothing matched.
func (c *talkToCmd) resolveTarget(ctx context.Context, s DiscordSession, guildID, value string) (id, name string, ok bool) {
	if isSnowflake(value) {
		if value == s.GetUserID() {
			return "", "", false
		}
		if member, err := s.GuildMember(guildID, value); err != nil {
			logger.FromContext(ctx).Warn("failed to resolve talkto target", "user_id", value, "error", err)
			return value, value, true
		} else if member != nil && member.User != nil {
			return member.User.ID, DisplayName(member.Nick, member.User.GlobalName, member.User.Username), true
		}
		return value, value, true
	}

	members, err := s.GuildMembers(guildID, "", 1000)
	if err != nil {
		logger.FromContext(ctx).Warn("failed to list guild members to resolve the talkto target", "error", err)
		return "", "", false
	}
	for _, member := range members {
		if member.User == nil || member.User.ID == s.GetUserID() {
			continue
		}
		display := DisplayName(member.Nick, member.User.GlobalName, member.User.Username)
		candidates := []string{display, member.User.Username}
		if member.User.Bot {
			candidates = append(candidates, display+" (bot)", member.User.Username+" (bot)")
		}
		for _, candidate := range candidates {
			if strings.EqualFold(candidate, value) {
				return member.User.ID, display, true
			}
		}
	}
	return "", "", false
}

// isSnowflake reports whether s is a Discord snowflake: a non-empty run of
// digits.
func isSnowflake(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (c *talkToCmd) logAudit(ctx context.Context, guildID, threadID, charID, cue string, messages []llm.Message, response, reasoning string, latency time.Duration) {
	system := ""
	if len(messages) > 0 && messages[0].Role == llm.RoleSystem {
		system = messages[0].Text()
	}
	c.audit.Log(ctx, guildID, threadID, charID, "", audit.Turn{
		Kind:      audit.KindTalkTo,
		Model:     c.model,
		Latency:   latency,
		System:    system,
		Prompt:    cue,
		Reasoning: reasoning,
		Response:  response,
	})
}

// buildTalkToCue assembles the user message for the turn: the directive to
// talk to the target, plus the invoker's guidance when given. The thread
// history and rolling summary in the assembled prompt carry the context.
func buildTalkToCue(targetName, guidance string) string {
	cue := fmt.Sprintf("Talk to %s in this channel: write your next message addressed to them, in character. Your message is posted with their mention prepended automatically, so do not write any <@…> mentions yourself.", targetName)
	if guidance != "" {
		cue += " Use this as guidance for the conversation: " + guidance
	}
	return cue
}

// autocompleteTalkToUsers suggests the guild's members (bots included, the
// bot itself excluded — it never answers its own messages), filtered by the
// query; bots are suffixed with " (bot)".
func autocompleteTalkToUsers(ctx context.Context, s DiscordSession, guildID, query string) []*discordgo.ApplicationCommandOptionChoice {
	query = strings.ToLower(query)
	members, err := s.GuildMembers(guildID, "", 1000)
	if err != nil {
		logger.FromContext(ctx).Warn("failed to list guild members for autocomplete", "error", err)
		return nil
	}
	var choices []*discordgo.ApplicationCommandOptionChoice
	for _, member := range members {
		if member.User == nil || member.User.ID == s.GetUserID() {
			continue
		}
		name := DisplayName(member.Nick, member.User.GlobalName, member.User.Username)
		if member.User.Bot {
			name += " (bot)"
		}
		if query != "" && !strings.Contains(strings.ToLower(name), query) && !strings.Contains(strings.ToLower(member.User.Username), query) {
			continue
		}
		choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: truncateToRuneLimit(name, 100), Value: member.User.ID})
	}
	return choices
}

func strPtr(s string) *string { return &s }
