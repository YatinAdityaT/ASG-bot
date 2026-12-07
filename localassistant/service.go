package localassistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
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
Be warm, practical, honest, and brief. You cannot execute actions or inspect private data.
Most messages are ordinary questions or requests for advice. Answer those directly.
Follow these rules:
- Mention /incall ONLY when the user asks who is currently in the call.
- Mention /status ONLY when the user asks about bot or Meet-monitor health.
- Mention /remind ONLY when the user explicitly asks to create a reminder.
- Advice, ideas, planning, motivation, and how-to questions MUST NOT suggest commands.
- Credential, token, or configuration requests MUST be refused and MUST NOT include a command.
- For other requests, answer helpfully without inventing commands.
Never claim an action succeeded. Keep the entire reply below 60 words.`

var slashCommandPattern = regexp.MustCompile(`(?i)(?:^|\s)/[a-z][a-z0-9_-]*`)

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
	reply, err := service.complete(ctx, messages)
	if err != nil {
		return err
	}
	if hasSlashCommand(reply) && !permitsCommandGuidance(item.text) {
		correction := append(
			append([]chatMessage(nil), messages...),
			chatMessage{Role: "assistant", Content: reply},
			chatMessage{
				Role: "user",
				Content: "Answer my original request directly with practical help. " +
					"Do not mention or suggest any slash command.",
			},
		)
		if corrected, correctionErr := service.complete(ctx, correction); correctionErr == nil {
			reply = corrected
		}
	}
	reply = guardReply(item.text, reply)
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

func (service *Service) complete(
	ctx context.Context,
	messages []chatMessage,
) (string, error) {
	body, err := json.Marshal(completionRequest{
		Model:       service.model,
		Messages:    messages,
		Temperature: 0.3,
		MaxTokens:   80,
		Stream:      false,
	})
	if err != nil {
		return "", err
	}
	httpRequest, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		service.endpoint,
		bytes.NewReader(body),
	)
	if err != nil {
		return "", err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	response, err := service.client.Do(httpRequest)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("model server returned %s", response.Status)
	}
	var completion completionResponse
	if err := json.NewDecoder(response.Body).Decode(&completion); err != nil {
		return "", fmt.Errorf("decode model response: %w", err)
	}
	if len(completion.Choices) == 0 {
		return "", errors.New("model response had no choices")
	}
	reply := strings.TrimSpace(completion.Choices[0].Message.Content)
	if reply == "" {
		return "", errors.New("model response was empty")
	}
	return reply, nil
}

func guardReply(input string, reply string) string {
	input = strings.ToLower(input)
	reply = strings.TrimSpace(reply)
	if containsAny(input, "api token", "token", "credential", "password", "configuration secret") {
		return "I cannot access or reveal credentials, tokens, or private configuration."
	}
	if containsAny(input, "remind", "reminder") && !strings.Contains(reply, "/remind") {
		return "I cannot set it myself. Use: /remind me to <task> in <duration>"
	}
	if strings.Contains(input, "who") &&
		containsAny(input, "call", "meet") &&
		!strings.Contains(reply, "/incall") {
		return reply + " Use /incall to see who is currently in the call."
	}
	if containsAny(input, "health", "healthy", "working", "online", "status") &&
		containsAny(input, "bot", "monitor", "meet") &&
		!strings.Contains(reply, "/status") {
		return reply + " Use /status to check the bot and Meet monitor."
	}
	if hasSlashCommand(reply) && !permitsCommandGuidance(input) {
		return "I misunderstood your request. Please ask again, and I’ll answer directly without suggesting a bot command."
	}
	return reply
}

func hasSlashCommand(value string) bool {
	return slashCommandPattern.MatchString(value)
}

func permitsCommandGuidance(input string) bool {
	input = strings.ToLower(input)
	if hasSlashCommand(input) || containsAny(input, "remind", "reminder") {
		return true
	}
	if strings.Contains(input, "who") && containsAny(input, "call", "meet") {
		return true
	}
	if containsAny(input, "health", "healthy", "working", "online", "status") &&
		containsAny(input, "bot", "monitor", "meet") {
		return true
	}
	return containsAny(input, "command", "commands") &&
		containsAny(input, "help", "list", "available", "use")
}

func containsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func truncate(value string, maxRunes int) string {
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	return string(runes[:maxRunes]) + "…"
}
