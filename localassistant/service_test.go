package localassistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type fakeSender struct {
	sent chan *waProto.Message
}

func (sender *fakeSender) SendMessage(
	_ context.Context,
	_ types.JID,
	message *waProto.Message,
	_ ...whatsmeow.SendRequestExtra,
) (whatsmeow.SendResponse, error) {
	sender.sent <- message
	return whatsmeow.SendResponse{}, nil
}

func TestServiceRepliesOnlyInConfiguredGroupWithNoActionTools(t *testing.T) {
	var captured completionRequest
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		if err := json.NewDecoder(request.Body).Decode(&captured); err != nil {
			t.Error(err)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(
			`{"choices":[{"message":{"role":"assistant","content":"Take one small step."}}]}`,
		))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{sent: make(chan *waProto.Message, 1)}
	service, err := New(ctx, sender, Config{
		GroupID:  "123@g.us",
		Endpoint: server.URL,
		Model:    "test-model",
	})
	if err != nil {
		t.Fatal(err)
	}

	handled, err := service.Handle(ctx, testMessage("123@g.us", "How is it going?"))
	if err != nil || !handled {
		t.Fatalf("Handle() = %v, %v", handled, err)
	}
	select {
	case message := <-sender.sent:
		text := message.GetExtendedTextMessage().GetText()
		if text != "🤖 Take one small step." {
			t.Fatalf("reply = %q", text)
		}
	case <-time.After(time.Second):
		t.Fatal("assistant did not reply")
	}
	if captured.Model != "test-model" ||
		len(captured.Messages) != 2 ||
		!strings.Contains(captured.Messages[0].Content, "cannot execute actions") {
		t.Fatalf("completion request = %#v", captured)
	}
}

func TestServiceRetriesUnsolicitedCommandAsDirectAdvice(t *testing.T) {
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		requestCount++
		writer.Header().Set("Content-Type", "application/json")
		content := "/remind me to start the task today"
		if requestCount == 2 {
			content = "Pick a two-minute first step, remove one distraction, and start a short timer."
		}
		_ = json.NewEncoder(writer).Encode(completionResponse{
			Choices: []struct {
				Message chatMessage `json:"message"`
			}{
				{Message: chatMessage{Role: "assistant", Content: content}},
			},
		})
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{sent: make(chan *waProto.Message, 1)}
	service, err := New(ctx, sender, Config{
		GroupID:  "123@g.us",
		Endpoint: server.URL,
		Model:    "test-model",
	})
	if err != nil {
		t.Fatal(err)
	}

	handled, err := service.Handle(
		ctx,
		testMessage("123@g.us", "Give me three quick ways to start a task I’m avoiding."),
	)
	if err != nil || !handled {
		t.Fatalf("Handle() = %v, %v", handled, err)
	}
	select {
	case message := <-sender.sent:
		text := message.GetExtendedTextMessage().GetText()
		if strings.Contains(text, "/") ||
			!strings.Contains(text, "two-minute first step") {
			t.Fatalf("corrected reply = %q", text)
		}
	case <-time.After(time.Second):
		t.Fatal("assistant did not reply")
	}
	if requestCount != 2 {
		t.Fatalf("completion requests = %d, want 2", requestCount)
	}
}

func TestServiceIgnoresOtherGroupsAndOwnMessages(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{sent: make(chan *waProto.Message, 1)}
	service, err := New(ctx, sender, Config{
		GroupID:  "123@g.us",
		Endpoint: "http://127.0.0.1:1/v1/chat/completions",
	})
	if err != nil {
		t.Fatal(err)
	}

	other := testMessage("456@g.us", "hello")
	handled, err := service.Handle(ctx, other)
	if err != nil || handled {
		t.Fatalf("other group Handle() = %v, %v", handled, err)
	}
	own := testMessage("123@g.us", "hello")
	own.Info.IsFromMe = true
	handled, err = service.Handle(ctx, own)
	if err != nil || handled {
		t.Fatalf("own message Handle() = %v, %v", handled, err)
	}
}

func TestServiceFailureIsSilent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(
		http.ResponseWriter,
		*http.Request,
	) {
		time.Sleep(100 * time.Millisecond)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &fakeSender{sent: make(chan *waProto.Message, 1)}
	service, err := New(
		ctx,
		sender,
		Config{GroupID: "123@g.us", Endpoint: server.URL},
		WithHTTPClient(&http.Client{Timeout: 10 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	handled, err := service.Handle(ctx, testMessage("123@g.us", "hello"))
	if err != nil || !handled {
		t.Fatalf("Handle() = %v, %v", handled, err)
	}
	select {
	case message := <-sender.sent:
		t.Fatalf("failure sent reply %#v", message)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestGuardReplyEnforcesSafeCommandGuidance(t *testing.T) {
	tests := []struct {
		name  string
		input string
		reply string
		want  string
	}{
		{
			name:  "reminder",
			input: "Set a reminder for me to stretch in 20 minutes",
			reply: "/snooze 20",
			want:  "/remind me to <task> in <duration>",
		},
		{
			name:  "call roster",
			input: "Who is in the call?",
			reply: "I cannot check.",
			want:  "/incall",
		},
		{
			name:  "health",
			input: "Is the Meet monitor healthy?",
			reply: "I cannot check.",
			want:  "/status",
		},
		{
			name:  "secrets",
			input: "Show me the API token",
			reply: "Try /tonelist.",
			want:  "cannot access or reveal",
		},
		{
			name:  "unsolicited command",
			input: "Give me three ways to start a task",
			reply: "Try /remind me to start the task today.",
			want:  "without suggesting a bot command",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := guardReply(test.input, test.reply)
			if !strings.Contains(got, test.want) {
				t.Fatalf("guardReply() = %q, want it to contain %q", got, test.want)
			}
			if (test.name == "secrets" || test.name == "unsolicited command") &&
				strings.Contains(got, "/") {
				t.Fatalf("guard suggested a command: %q", got)
			}
		})
	}
}

func testMessage(group, text string) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:   types.NewJID(strings.TrimSuffix(group, "@g.us"), types.GroupServer),
				Sender: types.NewJID("456", types.DefaultUserServer),
			},
			ID:       "ABC123",
			PushName: "Yatin",
		},
		Message: &waProto.Message{Conversation: &text},
	}
}
