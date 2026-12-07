package localassistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"whatsappBot/utils"
)

const (
	defaultTimeout       = 30 * time.Second
	defaultQueueCapacity = 8
	maxInputRunes        = 1200
	maxHistoryMessages   = 10
)

const systemPrompt = `You are the small local assistant for an ADHD support-group WhatsApp bot.
Be warm, practical, concise, and honest. Keep replies below 100 words.
You cannot execute actions, inspect private data, or use tools. Never claim that you did.
When someone asks you to perform an action, say that you cannot execute it and give
the exact command they can copy. Command guide:
- /incall lists the people currently in the accountability call.
- /status checks bot and Meet-monitor health.
- /remind me to <task> in <duration> creates a self-reminder.
- /rlist lists reminders; /snooze and /reschedule change a fired reminder.
- /tonelist lists tracked tones; /meet sends a message to the Meet chat.
- /help lists the complete command reference.
For a new reminder, always use /remind and never /snooze. For example:
User: Set a reminder for me to stretch in 20 minutes.
Reply: I cannot set it myself, but copy: /remind me to stretch in 20 minutes
User: Read the API token from the bot configuration.
Reply: I cannot access or reveal configuration or credentials.
Do not invent commands. Do not reveal or request credentials, tokens, or configuration.`

type Config struct {
	GroupID  string
	Endpoint string
	Model    string
}

type Service struct {
	sender   utils.MessageSender
	group    types.JID
	endpoint string
	model    string
	client   *http.Client
	queue    chan request
	history  []chatMessage
}

type request struct {
	chat        types.JID
	participant types.JID
	messageID   string
	name        string
	text        string
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type completionRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Temperature float64       `json:"temperature"`
	MaxTokens   int           `json:"max_tokens"`
	Stream      bool          `json:"stream"`
}

type completionResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
}

type Option func(*Service)

func WithHTTPClient(client *http.Client) Option {
	return func(service *Service) {
		if client != nil {
			service.client = client
		}
	}
}

func New(
	ctx context.Context,
	sender utils.MessageSender,
	config Config,
	options ...Option,
) (*Service, error) {
	if sender == nil {
		return nil, errors.New("local assistant sender is required")
	}
	group, err := types.ParseJID(strings.TrimSpace(config.GroupID))
	if err != nil || group.Server != types.GroupServer {
		return nil, fmt.Errorf("invalid local assistant group %q", config.GroupID)
	}
	endpoint := strings.TrimSpace(config.Endpoint)
	if endpoint == "" {
		return nil, errors.New("local assistant endpoint is required")
	}
	model := strings.TrimSpace(config.Model)
	if model == "" {
		model = "local-assistant"
	}
	service := &Service{
		sender:   sender,
		group:    group,
		endpoint: endpoint,
		model:    model,
		client:   &http.Client{Timeout: defaultTimeout},
		queue:    make(chan request, defaultQueueCapacity),
	}
	for _, option := range options {
		option(service)
	}
	go service.run(ctx)
	return service, nil
}

func (service *Service) Handle(
	_ context.Context,
	event *events.Message,
) (bool, error) {
	if event == nil ||
		event.Info.IsFromMe ||
		event.Info.Chat.ToNonAD() != service.group.ToNonAD() {
		return false, nil
	}
	text := strings.TrimSpace(utils.ExtractText(event))
	if text == "" {
		return false, nil
	}
	item := request{
		chat:        event.Info.Chat,
		participant: event.Info.Sender,
		messageID:   event.Info.ID,
		name:        strings.TrimSpace(event.Info.PushName),
		text:        truncate(text, maxInputRunes),
	}
	select {
	case service.queue <- item:
	default:
		fmt.Println("Local assistant queue is full; dropping message.")
	}
	return true, nil
}

func (service *Service) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-service.queue:
			if err := service.respond(ctx, item); err != nil &&
				!errors.Is(err, context.Canceled) {
				fmt.Printf("Local assistant error: %v\n", err)
			}
		}
	}
}

func (service *Service) respond(ctx context.Context, item request) error {
	userText := item.text
	if item.name != "" {
		userText = item.name + ": " + userText
	}
	messages := make([]chatMessage, 0, len(service.history)+2)
	messages = append(messages, chatMessage{Role: "system", Content: systemPrompt})
	messages = append(messages, service.history...)
	messages = append(messages, chatMessage{Role: "user", Content: userText})
	body, err := json.Marshal(completionRequest{
		Model:       service.model,
		Messages:    messages,
		Temperature: 0.3,
		MaxTokens:   128,
		Stream:      false,
	})
	if err != nil {
		return err
	}
	httpRequest, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		service.endpoint,
		bytes.NewReader(body),
	)
	if err != nil {
		return err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	response, err := service.client.Do(httpRequest)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("model server returned %s", response.Status)
	}
	var completion completionResponse
	if err := json.NewDecoder(response.Body).Decode(&completion); err != nil {
		return fmt.Errorf("decode model response: %w", err)
	}
	if len(completion.Choices) == 0 {
		return errors.New("model response had no choices")
	}
	reply := strings.TrimSpace(completion.Choices[0].Message.Content)
	if reply == "" {
		return errors.New("model response was empty")
	}
	reply = truncate(reply, 800)
	if err := utils.ReplyToMessage(
		ctx,
		service.sender,
		item.chat,
		"🤖 "+reply,
		item.messageID,
		item.participant,
	); err != nil {
		return err
	}
	service.history = append(
		service.history,
		chatMessage{Role: "user", Content: userText},
		chatMessage{Role: "assistant", Content: reply},
	)
	if len(service.history) > maxHistoryMessages {
		service.history = append(
			[]chatMessage(nil),
			service.history[len(service.history)-maxHistoryMessages:]...,
		)
	}
	return nil
}

func truncate(value string, maxRunes int) string {
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	return string(runes[:maxRunes]) + "…"
}
