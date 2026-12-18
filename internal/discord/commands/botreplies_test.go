package commands

import (
	"context"
	"os"
	"testing"

	"characterllm/internal/responses"

	"github.com/bwmarrin/discordgo"
)

func TestBotRepliesCmd_Execute(t *testing.T) {
	deps, s, dbPath := setupCommandTest(t)
	defer os.Remove(dbPath)
	ctx := context.Background()
	guildID := "guild1"
	cmd := &botRepliesCmd{session: deps.Session}

	var content string
	s.InteractionRespondFn = func(interaction *discordgo.Interaction, response *discordgo.InteractionResponse) error {
		content = response.Data.Content
		return nil
	}

	t.Run("on", func(t *testing.T) {
		if err := cmd.Execute(ctx, s, newAmbientInteraction("botreplies", stringOption("mode", "on"))); err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		got, err := deps.Session.GetBotReplies(ctx, guildID)
		if err != nil {
			t.Fatalf("GetBotReplies failed: %v", err)
		}
		if got == nil || !*got {
			t.Errorf("expected the guild preference to be true, got %v", got)
		}
		if content != responses.BotReplies.Enabled {
			t.Errorf("unexpected reply %q", content)
		}
	})

	t.Run("off", func(t *testing.T) {
		if err := cmd.Execute(ctx, s, newAmbientInteraction("botreplies", stringOption("mode", "off"))); err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		got, err := deps.Session.GetBotReplies(ctx, guildID)
		if err != nil {
			t.Fatalf("GetBotReplies failed: %v", err)
		}
		if got == nil || *got {
			t.Errorf("expected the guild preference to be false, got %v", got)
		}
		if content != responses.BotReplies.Disabled {
			t.Errorf("unexpected reply %q", content)
		}
	})
}
