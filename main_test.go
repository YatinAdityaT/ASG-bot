package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"whatsappBot/config"
	appdb "whatsappBot/db"
	"whatsappBot/meetmonitor"
	"whatsappBot/meetreminder"
	"whatsappBot/outbound"
	"whatsappBot/scheduler"
	"whatsappBot/utils"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	_ "modernc.org/sqlite"
)

type fakeMessageRouter struct {
	mu      sync.Mutex
	routed  int
	admins  map[string]struct{}
	handled bool
}

func (f *fakeMessageRouter) RouteMessageHandled(
	*sql.DB,
	context.Context,
	*events.Message,
) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routed++
	return f.handled, nil
}

func (f *fakeMessageRouter) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.routed
}

func (f *fakeMessageRouter) IsAdminSource(source types.MessageSource) bool {
	for _, jid := range []types.JID{source.Sender, source.SenderAlt} {
		if _, ok := f.admins[jid.ToNonAD().User]; ok {
			return true
		}
	}
	return false
}

type fakeToneResponder struct {
	mu      sync.Mutex
	matched int
}

func (f *fakeToneResponder) MatchAndAutoRespond(context.Context, *events.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.matched++
	return nil
}

func (f *fakeToneResponder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.matched
}

type fakeAccountabilityReplyRouter struct {
	handled bool
	calls   int
}

type fakeLocalAssistant struct {
	handled bool
	calls   int
}

func (assistant *fakeLocalAssistant) Handle(
	context.Context,
	*events.Message,
) (bool, error) {
	assistant.calls++
	return assistant.handled, nil
}

func (f *fakeAccountabilityReplyRouter) HandleAccountabilityReply(
	context.Context,
	*events.Message,
) (bool, error) {
	f.calls++
	return f.handled, nil
}

func TestEventHandlerRoutesOnlyAllowedGroups(t *testing.T) {
	router := &fakeMessageRouter{}
	responder := &fakeToneResponder{}
	allowed := allowedGroupSet([]string{"123@g.us"})
	handler := eventHandler(nil, context.Background(), router, responder, nil, nil, allowed)

	handler(groupMessage("999@g.us"))
	if router.count() != 0 || responder.count() != 0 {
		t.Fatal("disallowed group was processed")
	}

	handler(groupMessage("123@g.us"))
	if router.count() != 1 || responder.count() != 1 {
		t.Fatalf("allowed group calls = router %d, tone %d; want 1 each", router.count(), responder.count())
	}
}

func TestEventHandlerRoutesAdminDirectMessagesWithoutToneResponses(t *testing.T) {
	router := &fakeMessageRouter{admins: map[string]struct{}{"456": {}}}
	responder := &fakeToneResponder{}
	handler := eventHandler(nil, context.Background(), router, responder, nil, nil, nil)

	handler(directMessage("456"))

	if router.count() != 1 {
		t.Fatalf("admin DM routed %d times, want 1", router.count())
	}
	if responder.count() != 0 {
		t.Fatalf("admin DM tone responses = %d, want 0", responder.count())
	}
}

func TestEventHandlerDoesNotSendToneResponseAfterAccountabilityReply(t *testing.T) {
	router := &fakeMessageRouter{}
	responder := &fakeToneResponder{}
	accountabilityReplies := &fakeAccountabilityReplyRouter{handled: true}
	handler := eventHandler(
		nil,
		context.Background(),
		router,
		responder,
		accountabilityReplies,
		nil,
		allowedGroupSet([]string{"123@g.us"}),
	)

	handler(groupMessage("123@g.us"))

	if router.count() != 1 || accountabilityReplies.calls != 1 {
		t.Fatalf(
			"calls = router %d, accountability %d; want 1 each",
			router.count(),
			accountabilityReplies.calls,
		)
	}
	if responder.count() != 0 {
		t.Fatalf("tone responses = %d, want 0", responder.count())
	}
}

func TestEventHandlerStopsAfterCommandShapedMessage(t *testing.T) {
	router := &fakeMessageRouter{handled: true}
	responder := &fakeToneResponder{}
	accountabilityReplies := &fakeAccountabilityReplyRouter{}
	assistant := &fakeLocalAssistant{handled: true}
	handler := eventHandler(
		nil,
		context.Background(),
		router,
		responder,
		accountabilityReplies,
		assistant,
		allowedGroupSet([]string{"123@g.us"}),
	)

	handler(groupMessage("123@g.us"))

	if router.count() != 1 {
		t.Fatalf("command router calls = %d, want 1", router.count())
	}
	if accountabilityReplies.calls != 0 ||
		assistant.calls != 0 ||
		responder.count() != 0 {
		t.Fatalf(
			"post-command calls = accountability %d, assistant %d, tone %d; want none",
			accountabilityReplies.calls,
			assistant.calls,
			responder.count(),
		)
	}
}

func TestEventHandlerStopsAfterLocalAssistantAcceptsMessage(t *testing.T) {
	router := &fakeMessageRouter{}
	responder := &fakeToneResponder{}
	accountabilityReplies := &fakeAccountabilityReplyRouter{}
	assistant := &fakeLocalAssistant{handled: true}
	handler := eventHandler(
		nil,
		context.Background(),
		router,
		responder,
		accountabilityReplies,
		assistant,
		allowedGroupSet([]string{"123@g.us"}),
	)

	handler(groupMessage("123@g.us"))

	if assistant.calls != 1 {
		t.Fatalf("assistant calls = %d, want 1", assistant.calls)
	}
	if responder.count() != 0 {
		t.Fatalf("tone responses = %d, want 0", responder.count())
	}
}

func TestEventHandlerIgnoresNonAdminDirectMessages(t *testing.T) {
	router := &fakeMessageRouter{admins: map[string]struct{}{"456": {}}}
	responder := &fakeToneResponder{}
	handler := eventHandler(nil, context.Background(), router, responder, nil, nil, nil)

	handler(directMessage("789"))

	if router.count() != 0 || responder.count() != 0 {
		t.Fatal("non-admin DM was processed")
	}
}

func TestConnectClientFailsWhenQRChannelClosesWithoutPairing(t *testing.T) {
	client := &fakeLifecycleClient{
		qr: make(chan whatsmeow.QRChannelItem),
	}
	close(client.qr)

	err := connectClient(
		context.Background(),
		client,
		func() bool { return false },
		func(string) {},
		newAuthenticationWaiter(client),
	)
	if err == nil || !strings.Contains(err.Error(), "QR channel closed") {
		t.Fatalf("connectClient error = %v, want QR channel closure failure", err)
	}
}

func TestRunWaitsForActiveSchedulerWorkBeforeCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.Exec(`
		CREATE TABLE reminders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id TEXT NOT NULL,
			to_id TEXT NOT NULL,
			requested_by TEXT,
			message TEXT NOT NULL,
			remind_at DATETIME NOT NULL,
			body TEXT,
			requester_name TEXT,
			recurrence_kind TEXT NOT NULL DEFAULT 'none',
			recurrence_weekday INTEGER,
			active INTEGER NOT NULL DEFAULT 1,
			updated_at INTEGER
		);
		CREATE TABLE reminder_deliveries (
			message_id TEXT PRIMARY KEY,
			source_type TEXT NOT NULL,
			reminder_id INTEGER NOT NULL,
			chat_id TEXT NOT NULL,
			requester_jid TEXT NOT NULL,
			target_jid TEXT NOT NULL,
			scheduled_for INTEGER NOT NULL,
			delivered_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			acted_at INTEGER
		);
		CREATE TABLE birthdays (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id TEXT NOT NULL,
			name TEXT NOT NULL,
			birth_date DATE NOT NULL
		);
		CREATE TABLE birthday_deliveries (
			birthday_id INTEGER NOT NULL,
			delivery_year INTEGER NOT NULL,
			delivered_at DATETIME NOT NULL,
			PRIMARY KEY (birthday_id, delivery_year)
		);
		INSERT INTO reminders (chat_id, to_id, message, remind_at)
		VALUES ('123@g.us', '456@s.whatsapp.net', 'blocked reminder', ?);
	`, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{
		sendStarted: make(chan struct{}),
		releaseSend: make(chan struct{}),
	}

	deps := runtimeDependencies{
		setupStore: func(context.Context, string) (*store.Device, *sql.DB, error) {
			return &store.Device{ID: &deviceID}, database, nil
		},
		newClient: func(*store.Device, config.Config) lifecycleClient {
			return client
		},
		newToneManager: func(utils.MessageSender) (toneResponder, error) {
			return &fakeToneResponder{}, nil
		},
		startScheduler: func(ctx context.Context, database *sql.DB, sender utils.MessageSender, _ *outbound.Store, _ *meetreminder.Store, _ *meetmonitor.Service, _ string) <-chan struct{} {
			if !client.IsConnected() {
				t.Error("scheduler started before client connected")
			}
			return scheduler.NewScheduler(
				scheduler.NewRegistry(database),
				sender,
				time.Nanosecond,
			).Start(ctx)
		},
		renderQR: func(string) {},
	}

	done := make(chan error, 1)
	go func() {
		done <- runWithDependencies(ctx, config.Config{
			AdminNumbers:  []string{"456"},
			AllowedGroups: []string{"123@g.us"},
			DBPath:        "ignored.db",
			LogLevel:      "INFO",
		}, deps)
	}()

	select {
	case <-client.sendStarted:
	case <-time.After(time.Second):
		t.Fatal("scheduler work did not start")
	}
	cancel()

	select {
	case err := <-done:
		t.Fatalf("runWithDependencies returned before scheduler work exited: %v", err)
	default:
	}
	if client.isDisconnected() {
		t.Fatal("client disconnected while scheduler work was active")
	}
	if err := database.Ping(); err != nil {
		t.Fatalf("database closed while scheduler work was active: %v", err)
	}

	close(client.releaseSend)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runWithDependencies returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("runWithDependencies did not stop after scheduler work exited")
	}

	if !client.isDisconnected() {
		t.Fatal("client was not disconnected")
	}
	if err := database.Ping(); err == nil {
		t.Fatal("database remained open")
	}
}

func TestRunReturnsToneLoadingErrorBeforeConnecting(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	client := &fakeLifecycleClient{}
	want := errors.New("load tones")
	deps := runtimeDependencies{
		setupStore: func(context.Context, string) (*store.Device, *sql.DB, error) {
			return &store.Device{}, database, nil
		},
		newClient: func(*store.Device, config.Config) lifecycleClient {
			return client
		},
		newToneManager: func(utils.MessageSender) (toneResponder, error) {
			return nil, want
		},
		startScheduler: func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{} {
			t.Error("scheduler started after tone loading failure")
			return nil
		},
		renderQR: func(string) {},
	}

	err = runWithDependencies(context.Background(), config.Config{}, deps)
	if !errors.Is(err, want) {
		t.Fatalf("runWithDependencies error = %v, want wrapped tone error", err)
	}
	if client.connectCalls != 0 {
		t.Fatalf("Connect called %d times, want 0", client.connectCalls)
	}
	if err := database.Ping(); err == nil {
		t.Fatal("database remained open after startup failure")
	}
}

func TestRunWithAPIDisabledPreservesReminderOnlyStartup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{}
	schedulerStarted := make(chan struct{})

	deps := runtimeDependencies{
		setupStore: func(context.Context, string) (*store.Device, *sql.DB, error) {
			return &store.Device{ID: &deviceID}, database, nil
		},
		newClient: func(*store.Device, config.Config) lifecycleClient { return client },
		newToneManager: func(utils.MessageSender) (toneResponder, error) {
			return &fakeToneResponder{}, nil
		},
		newOutboundStore: func(*sql.DB, string) *outbound.Store {
			t.Error("outbound store created while API disabled")
			return nil
		},
		startAPI: func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error {
			t.Error("API started while disabled")
			return nil
		},
		startScheduler: func(ctx context.Context, _ *sql.DB, _ utils.MessageSender, outboundStore *outbound.Store, _ *meetreminder.Store, _ *meetmonitor.Service, accountabilityGroup string) <-chan struct{} {
			if outboundStore != nil {
				t.Error("disabled scheduler received outbound store")
			}
			if accountabilityGroup != "" {
				t.Errorf("disabled scheduler received accountability group %q", accountabilityGroup)
			}
			close(schedulerStarted)
			done := make(chan struct{})
			go func() {
				<-ctx.Done()
				close(done)
			}()
			return done
		},
		renderQR: func(string) {},
	}

	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, baseTestConfig(false), deps) }()
	<-schedulerStarted
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runWithDependencies error = %v", err)
	}
}

func TestRunEnabledAPIStartsAfterAuthenticationAndRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, database, err := appdb.SetupDB(context.Background(), filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{}
	client.loggedIn = true
	events := make(chan string, 4)
	apiDone := make(chan error, 1)
	schedulerDone := make(chan struct{})

	deps := runtimeDependencies{
		setupStore: func(context.Context, string) (*store.Device, *sql.DB, error) {
			return &store.Device{ID: &deviceID}, database, nil
		},
		newClient: func(*store.Device, config.Config) lifecycleClient { return client },
		newToneManager: func(utils.MessageSender) (toneResponder, error) {
			return &fakeToneResponder{}, nil
		},
		newOutboundStore: func(database *sql.DB, target string) *outbound.Store {
			events <- "store"
			return outbound.NewStore(database, target)
		},
		recoverSending: func(context.Context, *outbound.Store) (int64, error) {
			events <- "recover"
			return 1, nil
		},
		startAPI: func(ctx context.Context, _ config.Config, _ *sql.DB, _ utils.MessageSender, _ store.LIDStore, _ *outbound.Store, service *meetmonitor.Service, _ *meetreminder.Service) <-chan error {
			if !client.IsConnected() {
				t.Error("API started before WhatsApp authentication")
			}
			if service == nil {
				t.Fatal("API received nil Meet monitor service")
			}
			status, err := service.Status(ctx)
			if err != nil {
				t.Fatalf("service status: %v", err)
			}
			if !status.WhatsAppConnected {
				t.Error("service did not report connected fake client")
			}
			client.setConnected(false)
			status, err = service.Status(ctx)
			if err != nil {
				t.Fatalf("service status after disconnect: %v", err)
			}
			if status.WhatsAppConnected {
				t.Error("service did not report current disconnected fake client")
			}
			client.setConnected(true)
			events <- "api"
			return apiDone
		},
		startScheduler: func(_ context.Context, _ *sql.DB, _ utils.MessageSender, _ *outbound.Store, _ *meetreminder.Store, _ *meetmonitor.Service, accountabilityGroup string) <-chan struct{} {
			if accountabilityGroup != "456@g.us" {
				t.Errorf(
					"scheduler accountability group = %q, want 456@g.us",
					accountabilityGroup,
				)
			}
			events <- "scheduler"
			return schedulerDone
		},
		renderQR: func(string) {},
	}

	cfg := baseTestConfig(true)
	cfg.AccountabilityGroup = "456@g.us"
	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, cfg, deps) }()
	startupEvents := make([]string, 0, 4)
	for len(startupEvents) < 4 {
		select {
		case event := <-events:
			startupEvents = append(startupEvents, event)
		case <-time.After(time.Second):
			t.Fatalf("startup events = %q, want four events", strings.Join(startupEvents, ","))
		}
	}
	if got := strings.Join(startupEvents, ","); got != "store,recover,api,scheduler" {
		t.Fatalf("startup events = %q", got)
	}

	cancel()
	apiDone <- nil
	close(apiDone)
	close(schedulerDone)
	if err := <-done; err != nil {
		t.Fatalf("runWithDependencies error = %v", err)
	}
}

func TestRunEnabledAPIUsesSameMonitorServiceForCommands(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, database, err := appdb.SetupDB(context.Background(), filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{}
	client.loggedIn = true
	apiStarted := make(chan *meetmonitor.Service, 1)
	apiDone := make(chan error, 1)
	schedulerDone := make(chan struct{})

	deps := enabledRuntimeDependencies(database, &deviceID, client)
	deps.startAPI = func(_ context.Context, _ config.Config, _ *sql.DB, _ utils.MessageSender, _ store.LIDStore, _ *outbound.Store, service *meetmonitor.Service, _ *meetreminder.Service) <-chan error {
		apiStarted <- service
		return apiDone
	}
	deps.startScheduler = func(_ context.Context, _ *sql.DB, _ utils.MessageSender, _ *outbound.Store, _ *meetreminder.Store, _ *meetmonitor.Service, _ string) <-chan struct{} {
		return schedulerDone
	}

	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, baseTestConfig(true), deps) }()

	var service *meetmonitor.Service
	select {
	case service = <-apiStarted:
	case <-time.After(time.Second):
		t.Fatal("API did not receive monitor service")
	}

	setMonitorServiceMeeting(t, service, "shared-pointer-meeting")
	client.emit(commandMessage("/status"))

	if got := waitForSentText(t, client); !strings.Contains(got, "Meeting: shared-pointer-meeting") {
		t.Fatalf("status reply = %q, want shared monitor service meeting", got)
	}

	cancel()
	apiDone <- nil
	close(apiDone)
	close(schedulerDone)
	if err := <-done; err != nil {
		t.Fatalf("runWithDependencies error = %v", err)
	}
}

func TestRunRejectsConnectedClientThatIsNotLoggedIn(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{
		deferLogin: true,
		connectEvents: []interface{}{
			&events.Connected{},
			&events.Disconnected{},
		},
	}
	apiStarted := false
	schedulerStarted := false
	deps := enabledRuntimeDependencies(database, &deviceID, client)
	deps.startAPI = func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error {
		apiStarted = true
		done := make(chan error, 1)
		done <- errors.New("API must not start")
		return done
	}
	deps.startScheduler = func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{} {
		schedulerStarted = true
		done := make(chan struct{})
		close(done)
		return done
	}

	err = runWithDependencies(context.Background(), baseTestConfig(true), deps)
	if err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Fatalf("runWithDependencies error = %v, want authentication failure", err)
	}
	if apiStarted || schedulerStarted {
		t.Fatalf("components started before login: API=%t scheduler=%t", apiStarted, schedulerStarted)
	}
}

func TestRunStartsComponentsAfterLoggedInEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	connectComplete := make(chan struct{})
	client := &fakeLifecycleClient{
		deferLogin:      true,
		connectComplete: connectComplete,
	}
	apiDone := make(chan error, 1)
	schedulerDone := make(chan struct{})
	schedulerStarted := make(chan struct{})
	deps := enabledRuntimeDependencies(database, &deviceID, client)
	deps.startAPI = func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error {
		if !client.IsLoggedIn() {
			t.Error("API started before login")
		}
		return apiDone
	}
	deps.startScheduler = func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{} {
		if !client.IsLoggedIn() {
			t.Error("scheduler started before login")
		}
		close(schedulerStarted)
		return schedulerDone
	}

	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, baseTestConfig(true), deps) }()
	<-connectComplete
	client.setLoggedIn(true)
	client.emit(&events.Connected{})
	<-schedulerStarted
	cancel()
	apiDone <- nil
	close(apiDone)
	close(schedulerDone)
	if err := <-done; err != nil {
		t.Fatalf("runWithDependencies error = %v", err)
	}
}

func TestRunFreshPairStartsComponentsAfterLoggedInEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	connectComplete := make(chan struct{})
	client := &fakeLifecycleClient{
		qr:              make(chan whatsmeow.QRChannelItem),
		deferLogin:      true,
		connectComplete: connectComplete,
	}
	apiDone := make(chan error, 1)
	schedulerDone := make(chan struct{})
	schedulerStarted := make(chan struct{})
	deps := enabledRuntimeDependencies(database, nil, client)
	deps.startAPI = func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error {
		return apiDone
	}
	deps.startScheduler = func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{} {
		close(schedulerStarted)
		return schedulerDone
	}

	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, baseTestConfig(true), deps) }()
	<-connectComplete
	client.setLoggedIn(true)
	client.emit(&events.Connected{})
	<-schedulerStarted
	cancel()
	apiDone <- nil
	close(apiDone)
	close(schedulerDone)
	if err := <-done; err != nil {
		t.Fatalf("runWithDependencies error = %v", err)
	}
}

func TestRunContextCancellationWhileWaitingForLoginStartsNoComponents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	connectComplete := make(chan struct{})
	client := &fakeLifecycleClient{
		deferLogin:      true,
		connectComplete: connectComplete,
	}
	apiStarted := false
	schedulerStarted := false
	deps := enabledRuntimeDependencies(database, &deviceID, client)
	deps.startAPI = func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error {
		apiStarted = true
		return nil
	}
	deps.startScheduler = func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{} {
		schedulerStarted = true
		return nil
	}

	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, baseTestConfig(true), deps) }()
	<-connectComplete
	cancel()
	err = <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runWithDependencies error = %v, want context cancellation", err)
	}
	if apiStarted || schedulerStarted {
		t.Fatalf("components started before canceled login: API=%t scheduler=%t", apiStarted, schedulerStarted)
	}
}

func TestRunCancelsAPIBeforeSchedulerAndCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{}
	client.loggedIn = true
	apiRelease := make(chan struct{})
	schedulerRelease := make(chan struct{})
	apiCheckedScheduler := make(chan bool, 1)
	schedulerCanceled := make(chan struct{})
	schedulerStarted := make(chan struct{})
	var schedulerCtx context.Context

	deps := enabledRuntimeDependencies(database, &deviceID, client)
	deps.startAPI = func(apiCtx context.Context, _ config.Config, _ *sql.DB, _ utils.MessageSender, _ store.LIDStore, _ *outbound.Store, _ *meetmonitor.Service, _ *meetreminder.Service) <-chan error {
		done := make(chan error, 1)
		go func() {
			<-apiCtx.Done()
			apiCheckedScheduler <- schedulerCtx.Err() != nil
			<-apiRelease
			done <- nil
			close(done)
		}()
		return done
	}
	deps.startScheduler = func(ctx context.Context, _ *sql.DB, _ utils.MessageSender, _ *outbound.Store, _ *meetreminder.Store, _ *meetmonitor.Service, _ string) <-chan struct{} {
		schedulerCtx = ctx
		close(schedulerStarted)
		done := make(chan struct{})
		go func() {
			<-ctx.Done()
			close(schedulerCanceled)
			<-schedulerRelease
			close(done)
		}()
		return done
	}

	done := make(chan error, 1)
	go func() { done <- runWithDependencies(ctx, baseTestConfig(true), deps) }()
	<-schedulerStarted
	cancel()
	if canceledTooEarly := <-apiCheckedScheduler; canceledTooEarly {
		t.Fatal("scheduler context canceled before API completed")
	}
	assertRuntimeStillOpen(t, done, client, database)

	close(apiRelease)
	<-schedulerCanceled
	assertRuntimeStillOpen(t, done, client, database)

	close(schedulerRelease)
	if err := <-done; err != nil {
		t.Fatalf("runWithDependencies error = %v", err)
	}
	if !client.isDisconnected() {
		t.Fatal("client was not disconnected")
	}
	if err := database.Ping(); err == nil {
		t.Fatal("database remained open")
	}
}

func TestRunAPIStartupFailureCleansUpWithoutStartingScheduler(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	deviceID := types.NewJID("123", types.DefaultUserServer)
	client := &fakeLifecycleClient{}
	want := errors.New("bind failed")
	deps := enabledRuntimeDependencies(database, &deviceID, client)
	deps.startAPI = func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error {
		done := make(chan error, 1)
		done <- want
		close(done)
		return done
	}
	deps.startScheduler = func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{} {
		t.Error("scheduler started after API startup failure")
		return nil
	}

	err = runWithDependencies(context.Background(), baseTestConfig(true), deps)
	if !errors.Is(err, want) {
		t.Fatalf("runWithDependencies error = %v, want wrapped bind error", err)
	}
	if !client.isDisconnected() {
		t.Fatal("client was not disconnected after API startup failure")
	}
	if err := database.Ping(); err == nil {
		t.Fatal("database remained open after API startup failure")
	}
}

func enabledRuntimeDependencies(database *sql.DB, deviceID *types.JID, client *fakeLifecycleClient) runtimeDependencies {
	return runtimeDependencies{
		setupStore: func(context.Context, string) (*store.Device, *sql.DB, error) {
			return &store.Device{ID: deviceID}, database, nil
		},
		newClient: func(*store.Device, config.Config) lifecycleClient { return client },
		newToneManager: func(utils.MessageSender) (toneResponder, error) {
			return &fakeToneResponder{}, nil
		},
		newOutboundStore: func(database *sql.DB, target string) *outbound.Store {
			return outbound.NewStore(database, target)
		},
		recoverSending: func(context.Context, *outbound.Store) (int64, error) { return 0, nil },
		renderQR:       func(string) {},
	}
}

func baseTestConfig(apiEnabled bool) config.Config {
	return config.Config{
		AdminNumbers:   []string{"456"},
		AllowedGroups:  []string{"123@g.us"},
		DBPath:         "ignored.db",
		LogLevel:       "INFO",
		APIEnabled:     apiEnabled,
		APIAddr:        "127.0.0.1:0",
		APIToken:       "01234567890123456789012345678901",
		APITargetGroup: "123@g.us",
		MeetCode:       "jpy-ymgz-tdo",
	}
}

func assertRuntimeStillOpen(t *testing.T, done <-chan error, client *fakeLifecycleClient, database *sql.DB) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("runWithDependencies returned before lifecycle waits completed: %v", err)
	default:
	}
	if client.isDisconnected() {
		t.Fatal("client disconnected before lifecycle waits completed")
	}
	if err := database.Ping(); err != nil {
		t.Fatalf("database closed before lifecycle waits completed: %v", err)
	}
}

type fakeLifecycleClient struct {
	mu              sync.Mutex
	qr              chan whatsmeow.QRChannelItem
	connectErr      error
	sendErr         error
	deferLogin      bool
	connectCalls    int
	connected       bool
	loggedIn        bool
	disconnected    bool
	handler         whatsmeow.EventHandler
	messages        []*waProto.Message
	connectEvents   []interface{}
	connectComplete chan struct{}
	sendStarted     chan struct{}
	releaseSend     chan struct{}
	sendOnce        sync.Once
}

func (f *fakeLifecycleClient) AddEventHandler(handler whatsmeow.EventHandler) uint32 {
	f.handler = handler
	return 1
}

func (f *fakeLifecycleClient) Connect() error {
	f.mu.Lock()
	f.connectCalls++
	if f.connectErr == nil && f.qr == nil {
		f.connected = true
		if !f.deferLogin {
			f.loggedIn = true
		}
	}
	connectErr := f.connectErr
	connectEvents := append([]interface{}(nil), f.connectEvents...)
	f.mu.Unlock()

	for _, event := range connectEvents {
		f.emit(event)
	}
	if f.connectComplete != nil {
		close(f.connectComplete)
	}
	return connectErr
}

func (f *fakeLifecycleClient) Disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = false
	f.loggedIn = false
	f.disconnected = true
}

func (f *fakeLifecycleClient) isDisconnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disconnected
}

func (f *fakeLifecycleClient) GetQRChannel(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	return f.qr, nil
}

func (f *fakeLifecycleClient) IsConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeLifecycleClient) IsLoggedIn() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loggedIn
}

func (f *fakeLifecycleClient) setLoggedIn(loggedIn bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = loggedIn
	f.loggedIn = loggedIn
}

func (f *fakeLifecycleClient) setConnected(connected bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = connected
}

func (f *fakeLifecycleClient) emit(event interface{}) {
	f.mu.Lock()
	handler := f.handler
	f.mu.Unlock()
	if handler != nil {
		handler(event)
	}
}

func (f *fakeLifecycleClient) SendMessage(
	_ context.Context,
	_ types.JID,
	msg *waProto.Message,
	_ ...whatsmeow.SendRequestExtra,
) (whatsmeow.SendResponse, error) {
	if f.sendStarted != nil {
		f.sendOnce.Do(func() { close(f.sendStarted) })
		<-f.releaseSend
	}
	f.mu.Lock()
	f.messages = append(f.messages, msg)
	sendErr := f.sendErr
	f.mu.Unlock()
	return whatsmeow.SendResponse{}, sendErr
}

func groupMessage(jid string) *events.Message {
	chat, _ := types.ParseJID(jid)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat},
		},
	}
}

func directMessage(sender string) *events.Message {
	jid := types.NewJID(sender, types.DefaultUserServer)
	text := "/ping"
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

func commandMessage(text string) *events.Message {
	chat := types.NewJID("123", types.GroupServer)
	sender := types.NewJID("456", types.DefaultUserServer)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:   chat,
				Sender: sender,
			},
			ID: "message-id",
		},
		Message: &waProto.Message{Conversation: &text},
	}
}

func waitForSentText(t *testing.T, client *fakeLifecycleClient) string {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		client.mu.Lock()
		if len(client.messages) == 1 {
			text := client.messages[0].GetExtendedTextMessage().GetText()
			client.mu.Unlock()
			return text
		}
		client.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	client.mu.Lock()
	count := len(client.messages)
	client.mu.Unlock()
	t.Fatalf("sent %d messages, want 1", count)
	return ""
}

func setMonitorServiceMeeting(t *testing.T, service *meetmonitor.Service, meeting string) {
	t.Helper()
	value := reflect.ValueOf(service).Elem().FieldByName("meeting")
	reflect.NewAt(value.Type(), unsafe.Pointer(value.UnsafeAddr())).Elem().SetString(meeting)
}
