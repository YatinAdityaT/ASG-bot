package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"whatsappBot/accountability"
	"whatsappBot/accountabilitycalendar"
	"whatsappBot/bothealth"
	"whatsappBot/cmd"
	"whatsappBot/config"
	"whatsappBot/db"
	"whatsappBot/identity"
	"whatsappBot/localassistant"
	"whatsappBot/meetmonitor"
	"whatsappBot/meetreminder"
	"whatsappBot/messageapi"
	"whatsappBot/outbound"
	"whatsappBot/relay"
	"whatsappBot/scheduler"
	"whatsappBot/tone"
	"whatsappBot/utils"

	"github.com/mdp/qrterminal"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

type messageRouter interface {
	RouteMessageHandled(*sql.DB, context.Context, *events.Message) (bool, error)
}

type directMessageAuthorizer interface {
	IsAdminSource(types.MessageSource) bool
}

type toneResponder interface {
	MatchAndAutoRespond(context.Context, *events.Message) error
}

type accountabilityReplyRouter interface {
	HandleAccountabilityReply(
		context.Context,
		*events.Message,
	) (bool, error)
}

type localAssistantResponder interface {
	Handle(context.Context, *events.Message) (bool, error)
}

type lifecycleClient interface {
	utils.MessageSender
	AddEventHandler(whatsmeow.EventHandler) uint32
	Connect() error
	Disconnect()
	GetQRChannel(context.Context) (<-chan whatsmeow.QRChannelItem, error)
	IsConnected() bool
	IsLoggedIn() bool
}

type authenticationWaiter struct {
	client lifecycleClient
	once   sync.Once
	result chan error
}

func newAuthenticationWaiter(client lifecycleClient) *authenticationWaiter {
	return &authenticationWaiter{
		client: client,
		result: make(chan error, 1),
	}
}

func (waiter *authenticationWaiter) observe(evt interface{}) {
	switch event := evt.(type) {
	case *events.Connected:
		if waiter.client.IsLoggedIn() {
			waiter.complete(nil)
		}
	case *events.Disconnected:
		waiter.complete(errors.New("WhatsApp disconnected before authentication"))
	case *events.LoggedOut:
		waiter.complete(errors.New("WhatsApp logged out before authentication"))
	case *events.StreamReplaced:
		waiter.complete(errors.New("WhatsApp stream replaced before authentication"))
	case *events.ConnectFailure:
		waiter.complete(fmt.Errorf("WhatsApp authentication failed: %s", event.Message))
	}
}

func (waiter *authenticationWaiter) complete(err error) {
	waiter.once.Do(func() {
		waiter.result <- err
	})
}

func (waiter *authenticationWaiter) wait(ctx context.Context) error {
	if waiter.client.IsLoggedIn() {
		waiter.complete(nil)
	}
	select {
	case err := <-waiter.result:
		return err
	case <-ctx.Done():
		return fmt.Errorf("wait for WhatsApp authentication: %w", ctx.Err())
	}
}

type runtimeDependencies struct {
	setupStore       func(context.Context, string) (*store.Device, *sql.DB, error)
	newClient        func(*store.Device, config.Config) lifecycleClient
	newToneManager   func(utils.MessageSender) (toneResponder, error)
	newOutboundStore func(*sql.DB, string) *outbound.Store
	recoverSending   func(context.Context, *outbound.Store) (int64, error)
	startAPI         func(context.Context, config.Config, *sql.DB, utils.MessageSender, store.LIDStore, *outbound.Store, *meetmonitor.Service, *meetreminder.Service) <-chan error
	startScheduler   func(context.Context, *sql.DB, utils.MessageSender, *outbound.Store, *meetreminder.Store, *meetmonitor.Service, string) <-chan struct{}
	renderQR         func(string)
}

func eventHandler(
	database *sql.DB,
	ctx context.Context,
	commandManager messageRouter,
	toneManager toneResponder,
	accountabilityReplies accountabilityReplyRouter,
	assistant localAssistantResponder,
	allowedGroups map[string]struct{},
) whatsmeow.EventHandler {
	return func(evt interface{}) {
		switch v := evt.(type) {
		case *events.Message:
			_, allowedGroup := allowedGroups[v.Info.Chat.String()]
			if !allowedGroup {
				authorizer, supportsDirectMessages := commandManager.(directMessageAuthorizer)
				if !supportsDirectMessages ||
					!isDirectMessageChat(v.Info.Chat) ||
					!authorizer.IsAdminSource(v.Info.MessageSource) {
					return
				}
			}
			commandHandled, err := commandManager.RouteMessageHandled(
				database,
				ctx,
				v,
			)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Command handling error: %v\n", err)
			}
			if commandHandled {
				return
			}
			if !allowedGroup {
				return
			}
			if accountabilityReplies != nil {
				handled, err := accountabilityReplies.HandleAccountabilityReply(ctx, v)
				if err != nil {
					fmt.Fprintf(
						os.Stderr,
						"Accountability reply handling error: %v\n",
						err,
					)
				}
				if handled {
					return
				}
			}
			if assistant != nil {
				handled, err := assistant.Handle(ctx, v)
				if err != nil {
					fmt.Fprintf(os.Stderr, "Local assistant routing error: %v\n", err)
				}
				if handled {
					return
				}
			}
			if err := toneManager.MatchAndAutoRespond(ctx, v); err != nil {
				fmt.Fprintf(os.Stderr, "Tone response error: %v\n", err)
			}
		case *events.Connected:
			fmt.Println("WhatsApp client connected successfully!")
		case *events.Disconnected:
			fmt.Println("WhatsApp client disconnected.")
		case *events.PairSuccess:
			fmt.Println("Successfully paired with WhatsApp!")
		}
	}
}

func isDirectMessageChat(chat types.JID) bool {
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.HostedLIDServer:
		return true
	default:
		return false
	}
}

func allowedGroupSet(groups []string) map[string]struct{} {
	allowed := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		allowed[group] = struct{}{}
	}
	return allowed
}

func defaultRuntimeDependencies() runtimeDependencies {
	return runtimeDependencies{
		setupStore: func(ctx context.Context, path string) (*store.Device, *sql.DB, error) {
			container, database, err := db.SetupDB(ctx, path)
			if err != nil {
				return nil, nil, err
			}
			device, err := container.GetFirstDevice(ctx)
			if err != nil {
				database.Close()
				return nil, nil, fmt.Errorf("get first device: %w", err)
			}
			return device, database, nil
		},
		newClient: func(device *store.Device, cfg config.Config) lifecycleClient {
			return whatsmeow.NewClient(device, waLog.Stdout("Client", cfg.LogLevel, true))
		},
		newToneManager: func(sender utils.MessageSender) (toneResponder, error) {
			return tone.NewToneIManager(sender)
		},
		newOutboundStore: func(database *sql.DB, targetGroup string) *outbound.Store {
			return outbound.NewStore(database, targetGroup)
		},
		recoverSending: func(ctx context.Context, store *outbound.Store) (int64, error) {
			return store.RecoverSending(ctx)
		},
		startAPI: func(ctx context.Context, cfg config.Config, database *sql.DB, sender utils.MessageSender, lids store.LIDStore, outboundStore *outbound.Store, service *meetmonitor.Service, reminders *meetreminder.Service) <-chan error {
			options := []messageapi.Option{
				messageapi.WithMeetService(service),
				messageapi.WithMeetReminders(reminders),
				messageapi.WithAttendanceOTP(database, sender, lids),
				messageapi.WithBotHealth(bothealth.NewStore(database)),
				messageapi.WithGroupLister(sender),
			}
			if os.Getenv("ASG_BOT_RUNTIME_MODE") == "phone-bot" {
				settings, err := relay.Load(relay.RoleTermux, cfg.APIToken)
				if err != nil {
					done := make(chan error, 1)
					done <- err
					close(done)
					return done
				}
				options = append(
					options,
					messageapi.WithAdditionalBearerToken(settings.BearerToken()),
				)
			}
			return messageapi.New(cfg, outboundStore, time.Now, options...).Start(ctx)
		},
		startScheduler: func(ctx context.Context, database *sql.DB, sender utils.MessageSender, outboundStore *outbound.Store, reminderStore *meetreminder.Store, monitor *meetmonitor.Service, accountabilityGroup string) <-chan struct{} {
			registry := scheduler.NewRegistry(database, outboundStore)
			registry.AddProvider(scheduler.NewAccountabilityProvider(
				accountability.NewStore(database),
			))
			if reminderStore != nil && monitor != nil {
				registry.AddProvider(scheduler.NewMeetReminderProvider(reminderStore, monitor))
			}
			if monitor != nil && accountabilityGroup != "" {
				registry.AddProvider(scheduler.NewEngagementProvider(
					database,
					outbound.NewStore(database, accountabilityGroup),
					monitor,
					scheduler.WithStreakImageTarget(accountabilityGroup),
				))
			}
			return scheduler.NewScheduler(registry, sender, time.Second).Start(ctx)
		},
		renderQR: func(code string) {
			qrterminal.GenerateHalfBlock(code, qrterminal.L, os.Stdout)
		},
	}
}

func run(ctx context.Context, cfg config.Config) error {
	return runWithDependencies(ctx, cfg, defaultRuntimeDependencies())
}

func runWithDependencies(ctx context.Context, cfg config.Config, deps runtimeDependencies) (runErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	device, database, err := deps.setupStore(ctx, cfg.DBPath)
	if err != nil {
		return fmt.Errorf("set up database: %w", err)
	}
	defer func() {
		runErr = errors.Join(runErr, database.Close())
	}()
	startedAt := time.Now()
	runtimeStore := bothealth.NewStore(database)
	previousRun, err := runtimeStore.Begin(ctx, startedAt)
	if err != nil {
		return fmt.Errorf("begin bot runtime heartbeat: %w", err)
	}
	defer func() {
		runErr = errors.Join(runErr, runtimeStore.Close())
	}()
	defer func() {
		gracefulCtx, gracefulCancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer gracefulCancel()
		runErr = errors.Join(
			runErr,
			runtimeStore.MarkGraceful(gracefulCtx, time.Now()),
		)
	}()

	var outboundStore *outbound.Store
	if cfg.APIEnabled {
		outboundStore = deps.newOutboundStore(database, cfg.APITargetGroup)
		if _, err := deps.recoverSending(ctx, outboundStore); err != nil {
			return fmt.Errorf("recover outbound messages: %w", err)
		}
	}

	client := deps.newClient(device, cfg)
	defer client.Disconnect()

	var monitorService *meetmonitor.Service
	var meetReminderService *meetreminder.Service
	var meetReminderStore *meetreminder.Store
	if cfg.APIEnabled {
		notificationStore := outboundStore
		if cfg.MeetNotificationGroup != "" &&
			cfg.MeetNotificationGroup != cfg.APITargetGroup {
			notificationStore = outbound.NewStore(database, cfg.MeetNotificationGroup)
		}
		monitorService = meetmonitor.NewService(
			meetmonitor.NewStore(database),
			notificationStore,
			cfg.MeetCode,
			client.IsConnected,
			time.Now,
		)
		meetReminderStore = meetreminder.NewStore(database, time.Now)
		meetReminderService = meetreminder.NewService(
			meetReminderStore,
			identity.NewStore(database),
			time.Now,
		)
	}

	toneManager, err := deps.newToneManager(client)
	if err != nil {
		return fmt.Errorf("load tone indicators: %w", err)
	}
	var commandOptions []cmd.ManagerOption
	if catalog, ok := toneManager.(cmd.ToneCatalog); ok {
		commandOptions = append(commandOptions, cmd.WithToneCatalog(catalog))
	}
	if cfg.AccountabilityGroup != "" {
		commandOptions = append(
			commandOptions,
			cmd.WithDNDGroup(cfg.AccountabilityGroup),
		)
	}
	if monitorService != nil {
		commandOptions = append(
			commandOptions,
			cmd.WithStatusProvider(monitorService),
			cmd.WithMeetMessenger(monitorService),
			cmd.WithCallProvider(monitorService),
		)
	}
	commandManager := cmd.NewCommandManager(client, cfg.AdminNumbers, cancel, commandOptions...)
	accountabilityReplies := accountability.NewReplyHandler(
		accountability.NewStore(database),
		client,
		time.Now,
	)
	var assistant localAssistantResponder
	if cfg.LocalAssistantEnabled {
		assistant, err = localassistant.New(
			ctx,
			client,
			localassistant.Config{
				GroupID:  cfg.LocalAssistantGroup,
				Endpoint: cfg.LocalAssistantEndpoint,
				Model:    cfg.LocalAssistantModel,
				Executor: func(
					executeCtx context.Context,
					event *events.Message,
					command string,
				) (bool, error) {
					return commandManager.RouteGeneratedCommand(
						database,
						executeCtx,
						event,
						command,
					)
				},
			},
		)
		if err != nil {
			return fmt.Errorf("start local assistant: %w", err)
		}
	}
	handleEvent := eventHandler(
		database,
		ctx,
		commandManager,
		toneManager,
		accountabilityReplies,
		assistant,
		allowedGroupSet(cfg.AllowedGroups),
	)
	authWaiter := newAuthenticationWaiter(client)
	client.AddEventHandler(func(evt interface{}) {
		authWaiter.observe(evt)
		handleEvent(evt)
	})

	if err := connectClient(ctx, client, func() bool { return device.ID != nil }, deps.renderQR, authWaiter); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var apiDone <-chan error
	var apiCancel context.CancelFunc
	if cfg.APIEnabled {
		var apiCtx context.Context
		apiCtx, apiCancel = context.WithCancel(context.WithoutCancel(ctx))
		defer apiCancel()
		apiDone = deps.startAPI(
			apiCtx,
			cfg,
			database,
			client,
			device.LIDs,
			outboundStore,
			monitorService,
			meetReminderService,
		)
		select {
		case err, ok := <-apiDone:
			apiCancel()
			if !ok {
				return errors.New("start message API: server exited without a result")
			}
			if err == nil {
				return errors.New("start message API: server exited unexpectedly")
			}
			return fmt.Errorf("start message API: %w", err)
		default:
		}
	}

	schedulerCtx, schedulerCancel := context.WithCancel(context.WithoutCancel(ctx))
	if cfg.AccountabilityCalendarEnabled {
		calendarSync, calendarErr := accountabilitycalendar.New(
			database,
			accountabilitycalendar.Config{
				CalendarID:      cfg.AccountabilityCalendarID,
				CredentialsFile: cfg.AccountabilityCalendarCredentialsFile,
				ChatID:          cfg.AccountabilityCalendarChatID,
			},
		)
		if calendarErr != nil {
			schedulerCancel()
			return fmt.Errorf("configure accountability Calendar sync: %w", calendarErr)
		}
		if calendarErr := calendarSync.Sync(schedulerCtx); calendarErr != nil {
			fmt.Fprintf(
				os.Stderr,
				"Initial accountability Calendar sync failed: %v\n",
				calendarErr,
			)
		}
		calendarSync.Start(schedulerCtx, 2*time.Minute)
	}
	schedulerDone := deps.startScheduler(
		schedulerCtx,
		database,
		client,
		outboundStore,
		meetReminderStore,
		monitorService,
		cfg.AccountabilityGroup,
	)
	var heartbeatQueue *outbound.Store
	if cfg.APIEnabled && cfg.MeetNotificationGroup != "" {
		heartbeatQueue = outbound.NewStore(
			database,
			cfg.MeetNotificationGroup,
		)
	}
	heartbeatCtx, heartbeatCancel := context.WithCancel(
		context.WithoutCancel(ctx),
	)
	heartbeatRunner := bothealth.NewRunner(
		runtimeStore,
		nil,
		bothealth.WithMonitor(monitorService),
	)
	if heartbeatQueue != nil {
		heartbeatRunner = bothealth.NewRunner(
			runtimeStore,
			heartbeatQueue,
			bothealth.WithMonitor(monitorService),
		)
	}
	heartbeatDone := heartbeatRunner.Start(
		heartbeatCtx,
		previousRun,
		startedAt,
	)
	fmt.Println("Bot is running. Press Ctrl+C to exit.")

	var apiErr error
	apiResultRead := false
	if apiDone == nil {
		<-ctx.Done()
	} else {
		select {
		case <-ctx.Done():
		case err, ok := <-apiDone:
			apiResultRead = true
			if !ok {
				apiErr = errors.New("message API server exited without a result")
			} else {
				apiErr = err
			}
			if apiErr == nil && ctx.Err() == nil {
				apiErr = errors.New("message API server exited unexpectedly")
			}
			cancel()
		}
		apiCancel()
		if !apiResultRead {
			if err, ok := <-apiDone; ok {
				apiErr = err
			}
		}
	}
	schedulerCancel()
	<-schedulerDone
	heartbeatCancel()
	<-heartbeatDone
	fmt.Println("Shutting down bot...")
	return apiErr
}

func connectClient(
	ctx context.Context,
	client lifecycleClient,
	hasStoredDevice func() bool,
	renderQR func(string),
	authWaiter *authenticationWaiter,
) error {
	if hasStoredDevice() {
		fmt.Println("Existing session found. Connecting...")
		if err := client.Connect(); err != nil {
			return fmt.Errorf("connect existing session: %w", err)
		}
		if err := authWaiter.wait(ctx); err != nil {
			return fmt.Errorf("authenticate existing session: %w", err)
		}
		return nil
	}

	fmt.Println("No existing session found. Generating QR code...")
	qrChannel, err := client.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("get QR channel: %w", err)
	}

	connectResult := make(chan error, 1)
	go func() {
		connectResult <- client.Connect()
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-authWaiter.result:
			if err != nil {
				return fmt.Errorf("authenticate paired session: %w", err)
			}
			return nil
		case err := <-connectResult:
			if err != nil {
				return fmt.Errorf("connect for QR pairing: %w", err)
			}
			if client.IsLoggedIn() {
				return nil
			}
			connectResult = nil
		case event, ok := <-qrChannel:
			if !ok {
				if !hasStoredDevice() && !client.IsLoggedIn() {
					return errors.New("QR channel closed before pairing or authentication succeeded")
				}
				qrChannel = nil
				continue
			}
			if event.Event == "code" {
				fmt.Println("Scan this QR code with your WhatsApp app:")
				renderQR(event.Code)
			} else {
				fmt.Printf("QR event: %s\n", event.Event)
			}
		}
	}
}

func main() {
	localTime, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Timezone error: %v\n", err)
		os.Exit(1)
	}
	time.Local = localTime

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runtimeMode := os.Getenv("ASG_BOT_RUNTIME_MODE")
	if runtimeMode == "monitor-relay" {
		err = relay.RunWindowsGateway(
			ctx,
			cfg.APIAddr,
			cfg.APIToken,
			os.Stdout,
		)
	} else {
		if runtimeMode == "phone-bot" {
			go func() {
				if tunnelErr := relay.RunPhoneTunnel(
					ctx,
					cfg.APIToken,
					"http://"+cfg.APIAddr,
					os.Stdout,
				); tunnelErr != nil && !errors.Is(tunnelErr, context.Canceled) {
					fmt.Fprintf(os.Stderr, "Meet relay tunnel error: %v\n", tunnelErr)
				}
			}()
		}
		err = run(ctx, cfg)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "Startup error: %v\n", err)
		os.Exit(1)
	}
}
