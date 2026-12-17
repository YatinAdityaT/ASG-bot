package cmd

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"
	"whatsappBot/utils"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type fakeSender struct {
	messages []*waProto.Message
	err      error
}

func (f *fakeSender) SendMessage(
	_ context.Context,
	_ types.JID,
	msg *waProto.Message,
	_ ...whatsmeow.SendRequestExtra,
) (whatsmeow.SendResponse, error) {
	f.messages = append(f.messages, msg)
	return whatsmeow.SendResponse{}, f.err
}

func TestRouteMessageIgnoresDisabledCommands(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, nil, func() {})

	for _, text := range []string{"/echo hello", "/whoami"} {
		if err := manager.RouteMessage(nil, context.Background(), messageEvent(text)); err != nil {
			t.Fatalf("RouteMessage(%q) error = %v", text, err)
		}
	}
	if len(sender.messages) != 0 {
		t.Fatalf("disabled commands sent %d replies, want none", len(sender.messages))
	}
}

func TestRegisterCommandCompilesCaseInsensitiveRegexOnce(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, nil, func() {})
	manager.RegisterCommand(Command{
		Name:  "/test",
		Regex: regexp.MustCompile(`^/test$`),
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, _ CommandContext, _ []string) error {
			return nil
		},
	})

	registered := manager.commands["/test"].Regex
	if !registered.MatchString("/TEST") {
		t.Fatal("registered regex does not match command case-insensitively")
	}
	if err := manager.RouteMessage(nil, context.Background(), messageEvent("/TEST")); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if manager.commands["/test"].Regex != registered {
		t.Fatal("RouteMessage replaced the precompiled command regex")
	}
}

func TestRouteMessageRepliesToPing(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, nil, func() {})

	manager.RouteMessage(nil, context.Background(), messageEvent("/ping"))

	if got := sentText(t, sender); got != "Pong!" {
		t.Fatalf("ping reply = %q, want %q", got, "Pong!")
	}
}

func TestRouteMessageSupportsCaseInsensitiveBotAliases(t *testing.T) {
	for _, text := range []string{
		"bot ping",
		"Bot: Ping",
		"BOT, PING",
		"bOt - /ping",
	} {
		t.Run(text, func(t *testing.T) {
			sender := &fakeSender{}
			manager := NewCommandManager(sender, nil, func() {})

			handled, err := manager.RouteMessageHandled(
				nil,
				context.Background(),
				messageEvent(text),
			)
			if err != nil {
				t.Fatal(err)
			}
			if !handled {
				t.Fatal("bot alias was not consumed")
			}
			if got := sentText(t, sender); got != "Pong!" {
				t.Fatalf("alias reply = %q, want Pong!", got)
			}
		})
	}
}

func TestBotAliasSupportsRegisteredCommandsByDefault(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, nil, func() {})
	called := false
	manager.RegisterCommand(Command{
		Name:  "/custom",
		Regex: regexp.MustCompile(`^/custom$`),
		Callback: func(
			_ *sql.DB,
			_ context.Context,
			_ utils.MessageSender,
			_ CommandContext,
			_ []string,
		) error {
			called = true
			return nil
		},
	})

	handled, err := manager.RouteMessageHandled(
		nil,
		context.Background(),
		messageEvent("bot custom"),
	)
	if err != nil || !handled || !called {
		t.Fatalf("bot custom = handled %v, called %v, err %v", handled, called, err)
	}
}

func TestRouteMessageLeavesUnknownBotRequestsForAssistant(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, nil, func() {})

	for _, text := range []string{
		"bot is good or bad",
		"BOT unknown command",
	} {
		handled, err := manager.RouteMessageHandled(
			nil,
			context.Background(),
			messageEvent(text),
		)
		if err != nil {
			t.Fatalf("RouteMessageHandled(%q): %v", text, err)
		}
		if handled {
			t.Fatalf("unknown bot request %q was consumed before the assistant", text)
		}
	}
	if len(sender.messages) != 0 {
		t.Fatalf("unknown bot requests sent %d replies, want none", len(sender.messages))
	}

	for _, text := range []string{"robot help", "botany ping", "the bot help"} {
		handled, err := manager.RouteMessageHandled(
			nil,
			context.Background(),
			messageEvent(text),
		)
		if err != nil {
			t.Fatal(err)
		}
		if handled {
			t.Fatalf("ordinary sentence %q was treated as a command", text)
		}
	}

	handled, err := manager.RouteMessageHandled(
		nil,
		context.Background(),
		messageEvent("Bot:"),
	)
	if err != nil || !handled {
		t.Fatalf("empty bot alias Handle() = %v, %v; want consumed", handled, err)
	}
}

func TestBotAliasCannotInvokeDestructiveAdminCommand(t *testing.T) {
	sender := &fakeSender{}
	shutdownCalled := false
	manager := NewCommandManager(sender, []string{"456"}, func() {
		shutdownCalled = true
	})

	handled, err := manager.RouteMessageHandled(
		nil,
		context.Background(),
		messageEvent("Bot die"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if handled {
		t.Fatal("destructive admin alias was executed instead of being left for the safe assistant")
	}
	if shutdownCalled {
		t.Fatal("destructive admin alias shut down the bot")
	}
	if len(sender.messages) != 0 {
		t.Fatalf("destructive admin alias sent %d replies", len(sender.messages))
	}
}

func TestRouteMessageReturnsPingSendError(t *testing.T) {
	sendErr := errors.New("ping send failed")
	sender := &fakeSender{err: sendErr}
	manager := NewCommandManager(sender, nil, func() {})

	err := manager.RouteMessage(nil, context.Background(), messageEvent("/ping"))

	if !errors.Is(err, sendErr) {
		t.Fatalf("RouteMessage() error = %v, want %v", err, sendErr)
	}
}

func TestRouteMessageReturnsUnauthorizedReplySendError(t *testing.T) {
	sendErr := errors.New("denial send failed")
	sender := &fakeSender{err: sendErr}
	manager := NewCommandManager(sender, nil, func() {})

	err := manager.RouteMessage(nil, context.Background(), messageEvent("/die"))

	if !errors.Is(err, sendErr) {
		t.Fatalf("RouteMessage() error = %v, want %v", err, sendErr)
	}
}

func TestRouteMessageHelpPreservesNonAdminCommands(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, nil, func() {})

	if err := manager.RouteMessage(nil, context.Background(), messageEvent("/help")); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}

	reply := sentText(t, sender)
	for _, command := range []string{"/ping", "/help", "/remind", "/rlist", "/rupdate <key>", "/rdelete <key>"} {
		if !strings.Contains(reply, "`"+command+"`") {
			t.Errorf("help reply missing %q", command)
		}
	}
	for _, disabled := range []string{"/echo", "/whoami"} {
		if strings.Contains(reply, "`"+disabled+"`") {
			t.Errorf("help reply contains disabled command %q", disabled)
		}
	}
	if strings.Contains(reply, "`/die`") {
		t.Error("help reply contains admin-only /die command")
	}
}

func TestRouteMessageAdminHelpListsOnlyAdminCommands(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, []string{"456"}, func() {})

	if err := manager.RouteMessage(nil, context.Background(), messageEvent("/adminhelp")); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}

	reply := sentText(t, sender)
	for _, command := range []string{"/adminhelp", "/map", "/admins", "/die"} {
		if !strings.Contains(reply, "`"+command+"`") {
			t.Errorf("admin help reply missing %q", command)
		}
	}
	if strings.Contains(reply, "`/ping`") {
		t.Error("admin help reply contains regular /ping command")
	}
}

func TestRouteMessageIgnoresNonCommandText(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, nil, func() {})

	for _, text := range []string{"hello", "dnd yatin tomorrow"} {
		handled, err := manager.RouteMessageHandled(
			nil,
			context.Background(),
			messageEvent(text),
		)
		if err != nil || handled {
			t.Fatalf("RouteMessageHandled(%q) = %v, %v", text, handled, err)
		}
	}

	if len(sender.messages) != 0 {
		t.Fatalf("sent %d messages, want none", len(sender.messages))
	}
}

func TestRouteMessagePassesOnlyCaptureGroupsToCallback(t *testing.T) {
	sender := &fakeSender{}
	manager := NewCommandManager(sender, nil, func() {})
	var gotArgs []string
	manager.RegisterCommand(Command{
		Name:  "/test",
		Regex: regexp.MustCompile(`^/test (\d+) (.+)$`),
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, _ CommandContext, args []string) error {
			gotArgs = args
			return nil
		},
	})

	manager.RouteMessage(nil, context.Background(), messageEvent("/test 12 words here"))

	if len(gotArgs) != 2 || gotArgs[0] != "12" || gotArgs[1] != "words here" {
		t.Fatalf("callback args = %#v, want []string{%q, %q}", gotArgs, "12", "words here")
	}
}

func TestRouteMessagePassesInfoAndTrustedMentionsToCallback(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, nil, func() {})
	var got CommandContext
	manager.RegisterCommand(Command{
		Name:  "/test",
		Regex: regexp.MustCompile(`^/test$`),
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, commandCtx CommandContext, _ []string) error {
			got = commandCtx
			return nil
		},
	})
	mentioned := types.NewJID("789", types.DefaultUserServer)
	evt := messageEvent("/test")
	evt.Info.PushName = "Yatin"
	evt.Message = &waProto.Message{
		ExtendedTextMessage: &waProto.ExtendedTextMessage{
			Text: stringPointer("/test"),
			ContextInfo: &waProto.ContextInfo{
				MentionedJID: []string{mentioned.String()},
			},
		},
	}

	if err := manager.RouteMessage(nil, context.Background(), evt); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if got.Info.ID != evt.Info.ID || got.Info.PushName != "Yatin" {
		t.Errorf("context info = %#v, want event info", got.Info)
	}
	if len(got.Mentions) != 1 || got.Mentions[0] != mentioned {
		t.Errorf("context mentions = %#v, want %#v", got.Mentions, []types.JID{mentioned})
	}
}

func TestRouteMessageUsesPhoneNumberAlternativeForIdentity(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, []string{"456"}, func() {})
	var got CommandContext
	manager.RegisterCommand(Command{
		Name:           "/admin-test",
		Regex:          regexp.MustCompile(`^/admin-test$`),
		IsAdminCommand: true,
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, commandCtx CommandContext, _ []string) error {
			got = commandCtx
			return nil
		},
	})
	evt := messageEvent("/admin-test")
	evt.Info.Sender = types.NewJID("123456789", types.HiddenUserServer)
	evt.Info.SenderAlt = types.NewJID("456", types.DefaultUserServer)
	evt.Info.AddressingMode = types.AddressingModeLID

	if err := manager.RouteMessage(nil, context.Background(), evt); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if got.SenderIdentity != evt.Info.SenderAlt {
		t.Fatalf("SenderIdentity = %v, want %v", got.SenderIdentity, evt.Info.SenderAlt)
	}
	if got.Info.Sender != evt.Info.Sender {
		t.Fatalf("reply sender = %v, want original %v", got.Info.Sender, evt.Info.Sender)
	}
}

func TestRouteMessageAcceptsAdminNumberFromEitherWhatsAppIdentity(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, []string{"916355442207"}, func() {})
	called := false
	manager.RegisterCommand(Command{
		Name:           "/admin-test",
		Regex:          regexp.MustCompile(`^/admin-test$`),
		IsAdminCommand: true,
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, _ CommandContext, _ []string) error {
			called = true
			return nil
		},
	})
	evt := messageEvent("/admin-test")
	evt.Info.Sender = types.NewJID("123456789", types.DefaultUserServer)
	evt.Info.SenderAlt = types.NewJID("916355442207", types.DefaultUserServer)

	if err := manager.RouteMessage(nil, context.Background(), evt); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("admin callback was not called for matching alternative phone identity")
	}
}

func TestRouteMessagePreservesInvalidMentionMetadataError(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, nil, func() {})
	var got CommandContext
	manager.RegisterCommand(Command{
		Name:  "/test",
		Regex: regexp.MustCompile(`^/test$`),
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, commandCtx CommandContext, _ []string) error {
			got = commandCtx
			return nil
		},
	})
	evt := messageEvent("/test")
	evt.Message = &waProto.Message{
		ExtendedTextMessage: &waProto.ExtendedTextMessage{
			Text: stringPointer("/test"),
			ContextInfo: &waProto.ContextInfo{
				MentionedJID: []string{"not-a-jid"},
			},
		},
	}

	if err := manager.RouteMessage(nil, context.Background(), evt); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if len(got.Mentions) != 0 {
		t.Errorf("context mentions = %#v, want none", got.Mentions)
	}
	if got.MentionError == nil {
		t.Fatal("context mention error = nil, want malformed metadata error")
	}
}

func TestRouteMessagePreservesMalformedMentionAlongsideValidMention(t *testing.T) {
	manager := NewCommandManager(&fakeSender{}, nil, func() {})
	var got CommandContext
	manager.RegisterCommand(Command{
		Name:  "/test",
		Regex: regexp.MustCompile(`^/test$`),
		Callback: func(_ *sql.DB, _ context.Context, _ utils.MessageSender, commandCtx CommandContext, _ []string) error {
			got = commandCtx
			return nil
		},
	})
	mentioned := types.NewJID("789", types.DefaultUserServer)
	evt := messageEvent("/test")
	evt.Message = &waProto.Message{
		ExtendedTextMessage: &waProto.ExtendedTextMessage{
			Text: stringPointer("/test"),
			ContextInfo: &waProto.ContextInfo{
				MentionedJID: []string{mentioned.String(), "not-a-jid"},
			},
		},
	}

	if err := manager.RouteMessage(nil, context.Background(), evt); err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if len(got.Mentions) != 1 || got.Mentions[0] != mentioned {
		t.Errorf("context mentions = %#v, want valid mention preserved", got.Mentions)
	}
	if got.MentionError == nil {
		t.Fatal("context mention error = nil, want malformed metadata error")
	}
}

func messageEvent(text string) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:   types.NewJID("123", types.GroupServer),
				Sender: types.NewJID("456", types.DefaultUserServer),
			},
			ID: "message-id",
		},
		Message: &waProto.Message{Conversation: &text},
	}
}

func directMessageEvent(text, sender string) *events.Message {
	jid := types.NewJID(sender, types.DefaultUserServer)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:   jid,
				Sender: jid,
			},
			ID: "direct-message-id",
		},
		Message: &waProto.Message{Conversation: &text},
	}
}

func sentText(t *testing.T, sender *fakeSender) string {
	t.Helper()
	if len(sender.messages) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sender.messages))
	}
	return sender.messages[0].GetExtendedTextMessage().GetText()
}

func stringPointer(value string) *string {
	return &value
}
