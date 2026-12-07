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
			`{"choices":[{"message":{"role":"assistant","content":"Try /status."}}]}`,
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
		if text != "🤖 Try /status." {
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
