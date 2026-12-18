package commands

import (
	"context"

	"characterllm/internal/logger"
	"characterllm/internal/responses"
	"characterllm/internal/session"

	"github.com/bwmarrin/discordgo"
)

type botRepliesCmd struct {
	session *session.Manager
}

// Definition returns the Discord application command definition for the
// bot-replies toggle.
func (c *botRepliesCmd) Definition() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "botreplies",
		Description: "Enable or disable replying to messages from other bots.",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "mode",
				Description:  "Whether the bot answers other bots in this server.",
				Required:     true,
				Autocomplete: false,
				Choices: []*discordgo.ApplicationCommandOptionChoice{
					{Name: "on", Value: "on"},
					{Name: "off", Value: "off"},
				},
			},
		},
	}
}

// Execute stores the guild's bot-reply preference.
func (c *botRepliesCmd) Execute(ctx context.Context, s DiscordSession, i *discordgo.InteractionCreate) error {
	opt := i.ApplicationCommandData().GetOption("mode")
	if opt == nil {
		s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "Please choose `on` or `off`."},
		})
		return nil
	}
	enabled := opt.StringValue() == "on"

	if err := c.session.SetBotReplies(ctx, i.GuildID, enabled); err != nil {
		logger.FromContext(ctx).Error("failed to set bot replies", "error", err)
		s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: responses.BotReplies.Error},
		})
		return err
	}

	content := responses.BotReplies.Disabled
	if enabled {
		content = responses.BotReplies.Enabled
	}
	s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Content: content},
	})
	return nil
}
