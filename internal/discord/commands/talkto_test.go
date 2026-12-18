package commands

import (
	"context"
	"os"
	"strings"
	"testing"

	"characterllm/internal/conversation"
	"characterllm/internal/llm"
	"characterllm/internal/responses"
	"characterllm/internal/session"
	"characterllm/internal/testkit"

	"github.com/bwmarrin/discordgo"
)

func setupTalkToTest(t *testing.T) (*talkToCmd, *mockDiscordSession, *testkit.Env) {
	env := testkit.NewEnv(t)

	cmd := &talkToCmd{
		session:       env.Session,
		llm:           env.LLM,
		model:         "test-model",
		audit:         env.Audit,
		promptBuilder: conversation.NewPromptBuilder(env.LLM, env.Session, env.Config, env.Prompts),
		lock:          func(guildID, threadID string) func() { return func() {} },
	}
	return cmd, &mockDiscordSession{}, env
}

func seedCharacter(t *testing.T, env *testkit.Env) {
	t.Helper()
	ctx := context.Background()
	env.Session.SaveCharacterCard(ctx, "guild1", &session.CharacterCard{
		CharacterID: "char1",
		DisplayName: "TestChar",
		Description: "A test character",
	})
	env.Session.SetActiveCharacter(ctx, "guild1", "char1")
}

func TestTalkToCmd_Execute(t *testing.T) {
	cmd, s, env := setupTalkToTest(t)
	defer os.Remove(env.DBPath)
	seedCharacter(t, env)
	ctx := context.Background()

	s.GetUserIDFn = func() string { return "bot1" }
	s.GuildMemberFn = func(guildID, userID string) (*discordgo.Member, error) {
		if userID == "111222333444555666" {
			return &discordgo.Member{Nick: "Nine", User: &discordgo.User{ID: "111222333444555666", Username: "nine"}}, nil
		}
		return &discordgo.Member{User: &discordgo.User{ID: userID, Username: "someone"}}, nil
	}

	var responseType discordgo.InteractionResponseType
	var posted string
	var placeholderDeleted bool
	s.InteractionRespondFn = func(interaction *discordgo.Interaction, response *discordgo.InteractionResponse) error {
		responseType = response.Type
		return nil
	}
	s.ChannelMessageSendFn = func(channelID string, content string) (*discordgo.Message, error) {
		posted = content
		return nil, nil
	}
	s.InteractionResponseDeleteFn = func(interaction *discordgo.Interaction) error {
		placeholderDeleted = true
		return nil
	}

	var captured []llm.Message
	env.LLM.GenerateResponseFn = func(ctx context.Context, messages []llm.Message, model string) (string, string, error) {
		captured = messages
		return "Hey Nine!", "", nil
	}

	i := newAmbientInteraction("talkto", stringOption("user", "111222333444555666"))
	if err := cmd.Execute(ctx, s, i); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	// The interaction is acknowledged immediately — the 3-second response
	// window closes well before generation finishes — the opener is posted as
	// a fresh channel message, because the mention must ride in the
	// MESSAGE_CREATE other bots receive, and the deferred placeholder is
	// removed.
	if responseType != discordgo.InteractionResponseDeferredChannelMessageWithSource {
		t.Errorf("expected an immediate deferred ack, got type %v", responseType)
	}
	if posted != "<@111222333444555666> Hey Nine!" {
		t.Errorf("unexpected posted content %q", posted)
	}
	if !placeholderDeleted {
		t.Error("expected the deferred placeholder to be deleted")
	}

	// The cue is the directive alone — the thread history carries context —
	// and no channel transcript is fetched.
	if len(captured) == 0 {
		t.Fatal("expected LLM messages")
	}
	cue := captured[len(captured)-1].Text()
	if !strings.Contains(cue, "Talk to Nine") || !strings.Contains(cue, "next message") {
		t.Errorf("expected the talk directive naming the target, got %q", cue)
	}
	if strings.Contains(cue, "Recent messages") {
		t.Errorf("expected no channel transcript in the cue, got %q", cue)
	}

	// The cue is stored as the user row and the opener — without the mention
	// prefix, which is posting glue — as the assistant's message.
	history, err := env.Session.GetHistory(ctx, "guild1", "1", 10, 0)
	if err != nil {
		t.Fatalf("GetHistory failed: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("expected the cue and the opener stored, got %+v", history)
	}
	if history[0].Role != llm.RoleUser || history[0].Text() != cue {
		t.Errorf("expected the cue as the user row, got %+v", history[0])
	}
	if history[1].Role != llm.RoleAssistant || history[1].Text() != "Hey Nine!" {
		t.Errorf("expected the opener stored without the mention prefix, got %+v", history[1])
	}
}

func TestTalkToCmd_WithPrompt(t *testing.T) {
	cmd, s, env := setupTalkToTest(t)
	defer os.Remove(env.DBPath)
	seedCharacter(t, env)
	ctx := context.Background()

	s.GetUserIDFn = func() string { return "bot1" }
	s.GuildMemberFn = func(guildID, userID string) (*discordgo.Member, error) {
		if userID == "111222333444555666" {
			return &discordgo.Member{Nick: "Nine", User: &discordgo.User{ID: "111222333444555666", Username: "nine"}}, nil
		}
		return &discordgo.Member{User: &discordgo.User{ID: userID, Username: "someone"}}, nil
	}
	s.InteractionRespondFn = func(interaction *discordgo.Interaction, response *discordgo.InteractionResponse) error {
		return nil
	}

	var captured []llm.Message
	env.LLM.GenerateResponseFn = func(ctx context.Context, messages []llm.Message, model string) (string, string, error) {
		captured = messages
		return "Well then!", "", nil
	}

	opts := []*discordgo.ApplicationCommandInteractionDataOption{
		stringOption("user", "111222333444555666"),
		stringOption("prompt", "ask about their day"),
	}
	i := newAmbientInteraction("talkto", opts...)
	if err := cmd.Execute(ctx, s, i); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	if len(captured) == 0 {
		t.Fatal("expected LLM messages")
	}
	cue := captured[len(captured)-1].Text()
	if !strings.Contains(cue, "ask about their day") {
		t.Errorf("expected the guidance in the cue, got %q", cue)
	}
	if !strings.Contains(cue, "Talk to Nine") {
		t.Errorf("expected the opener instruction alongside the guidance, got %q", cue)
	}
}

func TestTalkToCmd_TypedNameResolves(t *testing.T) {
	cmd, s, env := setupTalkToTest(t)
	defer os.Remove(env.DBPath)
	seedCharacter(t, env)
	ctx := context.Background()

	s.GetUserIDFn = func() string { return "bot1" }
	s.GuildMembersFn = func(guildID string, after string, limit int) ([]*discordgo.Member, error) {
		return []*discordgo.Member{
			{User: &discordgo.User{ID: "555666777888999000", Username: "septapus", Bot: true}},
		}, nil
	}
	s.InteractionRespondFn = func(interaction *discordgo.Interaction, response *discordgo.InteractionResponse) error {
		return nil
	}
	var posted string
	s.ChannelMessageSendFn = func(channelID string, content string) (*discordgo.Message, error) {
		posted = content
		return nil, nil
	}
	env.LLM.GenerateResponseFn = func(ctx context.Context, messages []llm.Message, model string) (string, string, error) {
		return "Hello friend!", "", nil
	}

	// The autocomplete's " (bot)" suffix is part of what the user can type.
	i := newAmbientInteraction("talkto", stringOption("user", "Septapus (bot)"))
	if err := cmd.Execute(ctx, s, i); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	if posted != "<@555666777888999000> Hello friend!" {
		t.Errorf("unexpected posted content %q", posted)
	}
}

func TestTalkToCmd_UnknownUser(t *testing.T) {
	cmd, s, env := setupTalkToTest(t)
	defer os.Remove(env.DBPath)
	seedCharacter(t, env)

	s.GuildMembersFn = func(guildID string, after string, limit int) ([]*discordgo.Member, error) {
		return nil, nil
	}
	var content string
	s.InteractionRespondFn = func(interaction *discordgo.Interaction, response *discordgo.InteractionResponse) error {
		content = response.Data.Content
		return nil
	}
	env.LLM.GenerateResponseFn = func(ctx context.Context, messages []llm.Message, model string) (string, string, error) {
		t.Error("the LLM should not run for an unresolvable target")
		return "", "", nil
	}

	i := newAmbientInteraction("talkto", stringOption("user", "nobody"))
	if err := cmd.Execute(context.Background(), s, i); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if content != responses.TalkTo.UnknownUser {
		t.Errorf("expected the unknown-user notice, got %q", content)
	}
}

func TestTalkToCmd_NoCharacterSet(t *testing.T) {
	cmd, s, env := setupTalkToTest(t)
	defer os.Remove(env.DBPath)

	var content string
	s.InteractionRespondFn = func(interaction *discordgo.Interaction, response *discordgo.InteractionResponse) error {
		content = response.Data.Content
		return nil
	}

	i := newAmbientInteraction("talkto", stringOption("user", "user9"))
	if err := cmd.Execute(context.Background(), s, i); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if content == "" {
		t.Error("expected a no-character notice")
	}
}

func TestAutocompleteTalkToUsers_ExcludesSelf(t *testing.T) {
	s := &mockDiscordSession{
		GetUserIDFn: func() string { return "bot-self" },
		GuildMembersFn: func(guildID string, after string, limit int) ([]*discordgo.Member, error) {
			return []*discordgo.Member{
				{User: &discordgo.User{ID: "bot-self", Username: "ourbot", Bot: true}},
				{User: &discordgo.User{ID: "otherbot", Username: "septapus", Bot: true}},
				{User: &discordgo.User{ID: "human1", Username: "alice"}},
			}, nil
		},
	}

	choices := autocompleteTalkToUsers(context.Background(), s, "guild1", "")
	ids := map[string]bool{}
	for _, c := range choices {
		if id, isStr := c.Value.(string); isStr {
			ids[id] = true
		}
	}
	if ids["bot-self"] {
		t.Error("expected the bot's own account to be excluded")
	}
	if !ids["otherbot"] || !ids["human1"] {
		t.Errorf("expected the other members, got %v", ids)
	}
}
