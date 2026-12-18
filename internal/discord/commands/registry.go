package commands

import (
	"context"
	"fmt"
	"strings"

	"characterllm/internal/audit"
	"characterllm/internal/config"
	"characterllm/internal/conversation"
	"characterllm/internal/images"
	"characterllm/internal/llm"
	"characterllm/internal/logger"
	"characterllm/internal/research"
	"characterllm/internal/session"

	"github.com/bwmarrin/discordgo"
)

// Deps holds the dependencies of the command registry.
type Deps struct {
	Session       *session.Manager
	LLM           llm.LLMClient
	Model         string
	Audit         *audit.AuditLogger
	ImageClient   images.ImageClient
	Synthesizer   research.Synthesizer
	Config        *config.Config
	PromptBuilder *conversation.PromptBuilder
	Lock          func(guildID, threadID string) func()
}

// ErrUnknownCommand is returned by Registry.Execute for unregistered command names.
var ErrUnknownCommand = fmt.Errorf("unknown command")

type slashCommand interface {
	Definition() *discordgo.ApplicationCommand
	Execute(ctx context.Context, s DiscordSession, i *discordgo.InteractionCreate) error
}

// componentFunc handles one message component interaction.
type componentFunc func(ctx context.Context, s DiscordSession, i *discordgo.InteractionCreate)

// prefixRoute routes component custom IDs sharing a prefix to one handler.
type prefixRoute struct {
	prefix string
	handle componentFunc
}

// Registry is the constructed registry of the bot's commands: named slash
// commands plus the single dispatch point for message component interactions.
type Registry struct {
	session           *session.Manager
	byName            map[string]slashCommand
	componentRoutes   map[string]componentFunc
	componentPrefixes []prefixRoute
	defs              []*discordgo.ApplicationCommand
}

// New builds the command registry; it is the single place listing the bot's commands.
func New(d Deps) *Registry {
	setCharacter := &setCharacterCmd{session: d.Session, imageClient: d.ImageClient}
	createCharacter := &createCharacterCmd{session: d.Session, imageClient: d.ImageClient, synthesizer: d.Synthesizer, audit: d.Audit, config: d.Config}
	deleteCharacter := &deleteCharacterCmd{session: d.Session, imageClient: d.ImageClient}
	deleteThread := &deleteThreadCmd{session: d.Session, lock: d.Lock}
	editCharacter := &editCharacterCmd{session: d.Session, imageClient: d.ImageClient, synthesizer: d.Synthesizer, audit: d.Audit}
	viewCharacter := &viewCharacterCmd{session: d.Session, imageClient: d.ImageClient}

	registry := &Registry{
		session:         d.Session,
		byName:          make(map[string]slashCommand),
		componentRoutes: map[string]componentFunc{},
		componentPrefixes: []prefixRoute{
			{prefix: setCharacterImagePrefix, handle: createCharacter.handleImageSelection},
			{prefix: deleteConfirmPrefix, handle: deleteCharacter.handleDeleteConfirm},
			{prefix: deleteCancelPrefix, handle: deleteCharacter.handleDeleteCancel},
			{prefix: deleteThreadConfirmPrefix, handle: deleteThread.handleDeleteConfirm},
			{prefix: deleteThreadCancelPrefix, handle: deleteThread.handleDeleteCancel},
			{prefix: editAcceptPrefix, handle: editCharacter.handleEditAccept},
			{prefix: editRejectPrefix, handle: editCharacter.handleEditReject},
		},
	}
	var cmds []slashCommand
	if d.Config != nil && d.Config.Invite.CommandEnabled {
		cmds = append(cmds, &inviteCmd{clientID: d.Config.Discord.ClientID})
	}
	if d.Config != nil && d.Config.Ambient.Enabled {
		cmds = append(cmds, &addAmbientChannelCmd{session: d.Session})
		cmds = append(cmds, &removeAmbientChannelCmd{session: d.Session})
	}
	for _, cmd := range []slashCommand{
		&clearThreadCmd{session: d.Session, lock: d.Lock},
		&newThreadCmd{session: d.Session, lock: d.Lock},
		&setThreadCmd{session: d.Session, lock: d.Lock},
		deleteThread,
		&statusCmd{llm: d.LLM},
		setCharacter,
		viewCharacter,
		createCharacter,
		deleteCharacter,
		editCharacter,
		&setAvatarCmd{session: d.Session, imageClient: d.ImageClient},
		&botRepliesCmd{session: d.Session},
		&talkToCmd{session: d.Session, llm: d.LLM, model: d.Model, audit: d.Audit, promptBuilder: d.PromptBuilder, lock: d.Lock},
	} {
		cmds = append(cmds, cmd)
	}
	var adminOnly *int64
	if d.Config != nil && d.Config.General.CommandsAdminOnly {
		perms := int64(discordgo.PermissionAdministrator)
		adminOnly = &perms
	}
	for _, cmd := range cmds {
		def := cmd.Definition()
		def.DefaultMemberPermissions = adminOnly
		registry.byName[def.Name] = cmd
		registry.defs = append(registry.defs, def)
	}
	return registry
}

// Definitions returns all slash command definitions for Discord registration.
func (r *Registry) Definitions() []*discordgo.ApplicationCommand { return r.defs }

// Execute dispatches a slash command interaction by name.
func (r *Registry) Execute(ctx context.Context, name string, s DiscordSession, i *discordgo.InteractionCreate) error {
	cmd, ok := r.byName[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownCommand, name)
	}
	return cmd.Execute(ctx, s, i)
}

// HandleAutocomplete responds to autocomplete interactions on the character
// name options by suggesting the guild's saved characters, and on the thread
// options by suggesting the active character's threads.
func (r *Registry) HandleAutocomplete(ctx context.Context, s DiscordSession, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	if len(data.Options) == 0 || !data.Options[0].Focused {
		return
	}

	var choices []*discordgo.ApplicationCommandOptionChoice
	switch data.Name {
	case "addambientchannel":
		choices = autocompleteAmbientChannels(ctx, r.session, s, i.GuildID, data.Options[0].StringValue())
	case "removeambientchannel":
		choices = autocompleteRemoveAmbientChannels(ctx, r.session, s, i.GuildID, data.Options[0].StringValue())
	case "setthread", "deletethread":
		choices = autocompleteThreads(ctx, r.session, i.GuildID, data.Options[0].StringValue(), data.Name == "deletethread")
	case "talkto":
		choices = autocompleteTalkToUsers(ctx, s, i.GuildID, data.Options[0].StringValue())
	case "viewcharacterdetails", "deletecharacter", "editcharacter":
		choices = autocompleteCharacters(ctx, r.session, i.GuildID, data.Options[0].StringValue(), true)
	default:
		choices = autocompleteCharacters(ctx, r.session, i.GuildID, data.Options[0].StringValue(), false)
	}
	choices = capAutocompleteChoices(choices)
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	}); err != nil {
		logger.FromContext(ctx).Error("failed to respond to autocomplete", "command", data.Name, "query", data.Options[0].StringValue(), "choices", len(choices), "error", err)
	}
}

// HandleComponent dispatches message component interactions (buttons, select menus)
// to the command that owns the interaction's custom ID.
func (r *Registry) HandleComponent(ctx context.Context, s DiscordSession, i *discordgo.InteractionCreate) {
	id := i.MessageComponentData().CustomID
	if handle, ok := r.componentRoutes[id]; ok {
		handle(ctx, s, i)
		return
	}
	for _, route := range r.componentPrefixes {
		if strings.HasPrefix(id, route.prefix) {
			route.handle(ctx, s, i)
			return
		}
	}
}
