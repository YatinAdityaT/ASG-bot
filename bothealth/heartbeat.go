package bothealth

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"whatsappBot/meetmonitor"
	"whatsappBot/outbound"
)

const (
	defaultLocalInterval  = 5 * time.Second
	defaultHealthInterval = 30 * time.Second
	healthFailureLimit    = 3
)

type messageQueue interface {
	Create(context.Context, outbound.CreateRequest) (*outbound.Job, error)
}

type monitorStatusProvider interface {
	Status(context.Context) (meetmonitor.Status, error)
}

type Runner struct {
	store          *Store
	queue          messageQueue
	monitor        monitorStatusProvider
	now            func() time.Time
	localInterval  time.Duration
	healthInterval time.Duration
}

type RunnerOption func(*Runner)

func WithClock(now func() time.Time) RunnerOption {
	return func(runner *Runner) {
		runner.now = now
	}
}

func WithIntervals(local, health time.Duration) RunnerOption {
	return func(runner *Runner) {
		runner.localInterval = local
		runner.healthInterval = health
	}
}

func WithMonitor(monitor monitorStatusProvider) RunnerOption {
	return func(runner *Runner) {
		runner.monitor = monitor
	}
}

func NewRunner(store *Store, queue messageQueue, options ...RunnerOption) *Runner {
	runner := &Runner{
		store:          store,
		queue:          queue,
		now:            time.Now,
		localInterval:  defaultLocalInterval,
		healthInterval: defaultHealthInterval,
	}
	for _, option := range options {
		option(runner)
	}
	return runner
}

func (r *Runner) Start(
	ctx context.Context,
	previous *PreviousRun,
	startedAt time.Time,
) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if message := StartupMessage(previous, startedAt); message != "" {
			r.queueMessage(ctx, startupKey(startedAt), message)
		}

		localTicker := time.NewTicker(r.localInterval)
		defer localTicker.Stop()
		var healthTicker *time.Ticker
		var healthChecks <-chan time.Time
		if r.monitor != nil && r.queue != nil {
			healthTicker = time.NewTicker(r.healthInterval)
			healthChecks = healthTicker.C
			defer healthTicker.Stop()
		}
		states := map[string]*componentAlertState{
			"meet-monitor": {},
			"whatsapp":     {},
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-localTicker.C:
				if err := r.store.Heartbeat(ctx, r.now()); err != nil {
					fmt.Fprintf(os.Stderr, "Bot heartbeat persistence error: %v\n", err)
				}
			case <-healthChecks:
				r.checkHealth(ctx, states)
			}
		}
	}()
	return done
}

type componentAlertState struct {
	failures  int
	alerted   bool
	detected  time.Time
	lastError string
}

func (r *Runner) checkHealth(
	ctx context.Context,
	states map[string]*componentAlertState,
) {
	now := r.now()
	status, err := r.monitor.Status(ctx)
	if err != nil {
		r.updateComponent(
			ctx, states["meet-monitor"], "meet-monitor", false,
			"health status failed: "+err.Error(), now,
		)
		return
	}
	r.updateComponent(
		ctx,
		states["meet-monitor"],
		"meet-monitor",
		status.MonitorState == "online",
		"state: "+strings.TrimSpace(status.MonitorState),
		now,
	)
	r.updateComponent(
		ctx,
		states["whatsapp"],
		"whatsapp",
		status.WhatsAppConnected,
		"connection unavailable",
		now,
	)
}

func (r *Runner) updateComponent(
	ctx context.Context,
	state *componentAlertState,
	component string,
	healthy bool,
	detail string,
	now time.Time,
) {
	if healthy {
		state.failures = 0
		if !state.alerted {
			return
		}
		r.queueMessage(
			ctx,
			fmt.Sprintf("health-recovered-%s-%d", component, state.detected.Unix()),
			"🟢 RESOLVED: "+componentLabel(component)+" is online again\n"+
				"Recovered: "+formatTime(now),
		)
		*state = componentAlertState{}
		return
	}

	state.failures++
	state.lastError = detail
	if state.alerted || state.failures < healthFailureLimit {
		return
	}
	state.alerted = true
	state.detected = now
	r.queueMessage(
		ctx,
		fmt.Sprintf("health-error-%s-%d", component, now.Unix()),
		"🔴 ERROR: "+componentLabel(component)+" is offline\n"+
			"Detected: "+formatTime(now)+"\n"+
			"Detail: "+detail,
	)
}

func componentLabel(component string) string {
	switch component {
	case "meet-monitor":
		return "Meet monitor"
	case "whatsapp":
		return "WhatsApp connection"
	default:
		return component
	}
}

func (r *Runner) queueMessage(ctx context.Context, key, text string) {
	if r.queue == nil {
		return
	}
	if _, err := r.queue.Create(ctx, outbound.CreateRequest{
		IdempotencyKey: key,
		Text:           text,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Bot heartbeat queue error: %v\n", err)
	}
}

func StartupMessage(previous *PreviousRun, now time.Time) string {
	if previous == nil || previous.StoppedGracefully {
		return ""
	}
	outage := now.Sub(previous.LastHeartbeatAt)
	if outage < 0 {
		outage = 0
	}
	return "⚠️ Bot recovered after an unexpected stop.\n" +
		"Last local heartbeat: " + formatTime(previous.LastHeartbeatAt) + "\n" +
		"Recovered: " + formatTime(now) + "\n" +
		"Estimated outage: " + formatDuration(outage)
}

func startupKey(startedAt time.Time) string {
	return fmt.Sprintf("bot-start-%d", startedAt.UTC().UnixNano())
}

func formatTime(value time.Time) string {
	ist := time.FixedZone("IST", 5*60*60+30*60)
	return value.In(ist).Format("2 Jan 2006, 3:04 PM IST")
}

func formatDuration(value time.Duration) string {
	value = value.Round(time.Minute)
	if value < time.Minute {
		return "<1m"
	}
	hours := int(value / time.Hour)
	minutes := int(value%time.Hour) / int(time.Minute)
	if hours == 0 {
		return fmt.Sprintf("%dm", minutes)
	}
	if minutes == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, minutes)
}
