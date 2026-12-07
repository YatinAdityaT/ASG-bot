package meetmonitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"whatsappBot/outbound"
)

const (
	monitorOfflineAfter = 90 * time.Second
	captureTimeWindow   = 5 * time.Minute
)

var canonicalSessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Service struct {
	mu        sync.Mutex
	store     StateStore
	jobs      JobCreator
	messages  []Message
	meeting   string
	connected func() bool
	now       func() time.Time
}

func NewService(store StateStore, jobs JobCreator, meeting string, connected func() bool, now func() time.Time) *Service {
	if connected == nil {
		connected = func() bool { return false }
	}
	if now == nil {
		now = time.Now
	}
	return &Service{
		store:     store,
		jobs:      jobs,
		meeting:   meeting,
		connected: connected,
		now:       now,
	}
}

func (s *Service) NotificationJobs() JobCreator {
	return s.jobs
}

func (s *Service) Process(ctx context.Context, snapshot Snapshot) (Result, error) {
	now := s.now().UTC()
	normalized, snapshotHash, err := normalizeSnapshot(snapshot, s.meeting, now)
	if err != nil {
		return Result{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	previous, err := s.store.Load(ctx, s.meeting)
	if errors.Is(err, ErrNotSeen) {
		joinedAt := participantJoinTimes(normalized.Participants, nil, false, now)
		return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "baseline", nil)
	}
	if err != nil {
		return Result{}, err
	}
	joinedAt := participantJoinTimes(
		normalized.Participants,
		previous.JoinedAt,
		true,
		now,
	)

	if normalized.SessionID != previous.SessionID {
		return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "baseline", nil)
	}
	if normalized.Sequence < previous.Sequence {
		return s.result("stale", previous.Sequence, now, isOnline(now, previous.LastHeartbeatAt), 0), nil
	}
	if normalized.Sequence == previous.Sequence {
		if snapshotHash != previous.SnapshotHash {
			return Result{}, ErrSequenceConflict
		}
		if !isOnline(now, previous.LastHeartbeatAt) {
			return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "baseline", nil)
		}
		return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "replay", nil)
	}

	if !isOnline(now, previous.LastHeartbeatAt) ||
		(!previous.ForwardingEnabled && normalized.ForwardingEnabled) {
		return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "baseline", nil)
	}
	if !normalized.ForwardingEnabled {
		return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "no_change", nil)
	}

	changes := diffParticipants(previous.Participants, normalized.Participants)
	if len(changes) == 0 {
		return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "no_change", nil)
	}
	return s.accept(ctx, normalized, snapshotHash, now, joinedAt, "changed", changes)
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	now := s.now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.store.Load(ctx, s.meeting)
	if errors.Is(err, ErrNotSeen) {
		return Status{
			BotOnline:         true,
			WhatsAppConnected: s.connected(),
			MonitorState:      "never_seen",
			Meeting:           s.meeting,
		}, nil
	}
	if err != nil {
		return Status{}, err
	}

	monitorState := "offline"
	if isOnline(now, state.LastHeartbeatAt) {
		monitorState = "online"
	}
	lastHeartbeatAt := state.LastHeartbeatAt
	return Status{
		BotOnline:         true,
		WhatsAppConnected: s.connected(),
		MonitorState:      monitorState,
		LastHeartbeatAt:   &lastHeartbeatAt,
		Meeting:           state.Meeting,
		Participants:      len(state.Participants),
		ForwardingEnabled: state.ForwardingEnabled,
		ExtensionVersion:  state.ExtensionVersion,
	}, nil
}

func (s *Service) CallRoster(ctx context.Context) (CallRoster, error) {
	now := s.now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.store.Load(ctx, s.meeting)
	if errors.Is(err, ErrNotSeen) {
		return CallRoster{MonitorState: "never_seen"}, nil
	}
	if err != nil {
		return CallRoster{}, err
	}

	monitorState := "offline"
	if isOnline(now, state.LastHeartbeatAt) {
		monitorState = "online"
	}
	return CallRoster{
		MonitorState: monitorState,
		Participants: append([]Participant(nil), state.Participants...),
		JoinedAt:     copyJoinTimes(state.JoinedAt),
	}, nil
}

func (s *Service) Attendance(
	ctx context.Context,
	from time.Time,
	to time.Time,
) ([]AttendanceSpan, error) {
	from = from.UTC()
	to = to.UTC()
	if from.IsZero() || to.IsZero() || !from.Before(to) ||
		to.Sub(from) > 400*24*time.Hour {
		return nil, ErrInvalidAttendanceRange
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	spans, err := s.store.ListAttendance(ctx, s.meeting, from, to)
	if err != nil {
		return nil, err
	}
	state, err := s.store.Load(ctx, s.meeting)
	if errors.Is(err, ErrNotSeen) {
		return spans, nil
	}
	if err != nil {
		return nil, err
	}
	if isOnline(s.now().UTC(), state.LastHeartbeatAt) {
		return spans, nil
	}

	heartbeat := state.LastHeartbeatAt.UTC()
	result := make([]AttendanceSpan, 0, len(spans))
	for _, span := range spans {
		if span.LeftAt == nil {
			leftAt := heartbeat
			if leftAt.Before(span.JoinedAt) {
				leftAt = span.JoinedAt
			}
			span.LeftAt = &leftAt
			span.EndReason = "monitor_gap"
		}
		if span.JoinedAt.Before(to) && span.LeftAt != nil && span.LeftAt.After(from) {
			result = append(result, span)
		}
	}
	return result, nil
}

func (s *Service) AttendanceMedia(
	ctx context.Context,
	from time.Time,
	to time.Time,
) ([]AttendanceMediaSpan, error) {
	from = from.UTC()
	to = to.UTC()
	if from.IsZero() || to.IsZero() || !from.Before(to) ||
		to.Sub(from) > 400*24*time.Hour {
		return nil, ErrInvalidAttendanceRange
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	spans, err := s.store.ListAttendanceMedia(ctx, s.meeting, from, to)
	if err != nil {
		return nil, err
	}
	state, err := s.store.Load(ctx, s.meeting)
	if errors.Is(err, ErrNotSeen) {
		return spans, nil
	}
	if err != nil {
		return nil, err
	}
	if isOnline(s.now().UTC(), state.LastHeartbeatAt) {
		return spans, nil
	}

	heartbeat := state.LastHeartbeatAt.UTC()
	result := make([]AttendanceMediaSpan, 0, len(spans))
	for _, span := range spans {
		if span.EndedAt == nil {
			endedAt := heartbeat
			if endedAt.Before(span.StartedAt) {
				endedAt = span.StartedAt
			}
			span.EndedAt = &endedAt
			span.EndReason = "monitor_gap"
		}
		if span.StartedAt.Before(to) &&
			span.EndedAt != nil && span.EndedAt.After(from) {
			result = append(result, span)
		}
	}
	return result, nil
}

func (s *Service) MonitorDowntime(
	ctx context.Context,
	from time.Time,
	to time.Time,
) ([]MonitorAvailabilitySpan, error) {
	from = from.UTC()
	to = to.UTC()
	if from.IsZero() || to.IsZero() || !from.Before(to) ||
		to.Sub(from) > 400*24*time.Hour {
		return nil, ErrInvalidAttendanceRange
	}

	observedTo := to
	now := s.now().UTC()
	if now.Before(observedTo) {
		observedTo = now
	}
	if !from.Before(observedTo) {
		return []MonitorAvailabilitySpan{}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	online, err := s.store.ListMonitorAvailability(ctx, s.meeting, from, observedTo)
	if err != nil {
		return nil, err
	}
	state, stateErr := s.store.Load(ctx, s.meeting)
	if stateErr != nil && !errors.Is(stateErr, ErrNotSeen) {
		return nil, stateErr
	}
	onlineThrough := observedTo
	if stateErr == nil && !isOnline(now, state.LastHeartbeatAt) &&
		state.LastHeartbeatAt.Before(onlineThrough) {
		onlineThrough = state.LastHeartbeatAt.UTC()
	}

	gaps := make([]MonitorAvailabilitySpan, 0)
	if len(online) == 0 {
		return gaps, nil
	}
	cursor := online[0].StartedAt.UTC()
	if cursor.Before(from) {
		cursor = from
	}
	for _, span := range online {
		start := span.StartedAt.UTC()
		if start.Before(from) {
			start = from
		}
		end := onlineThrough
		if span.EndedAt != nil && span.EndedAt.Before(end) {
			end = span.EndedAt.UTC()
		}
		if end.After(observedTo) {
			end = observedTo
		}
		if end.Before(start) {
			continue
		}
		if start.After(cursor) {
			gapEnd := start
			gaps = append(gaps, MonitorAvailabilitySpan{
				StartedAt: cursor,
				EndedAt:   &gapEnd,
			})
		}
		if end.After(cursor) {
			cursor = end
		}
	}
	if cursor.Before(observedTo) {
		gapEnd := observedTo
		gaps = append(gaps, MonitorAvailabilitySpan{
			StartedAt: cursor,
			EndedAt:   &gapEnd,
		})
	}
	return gaps, nil
}

func (s *Service) accept(
	ctx context.Context,
	snapshot Snapshot,
	snapshotHash string,
	now time.Time,
	joinedAt map[string]time.Time,
	status string,
	changes []participantChange,
) (Result, error) {
	queued := 0
	for _, change := range changes {
		text, err := FormatEvent(change.changeType, change.name, "")
		if err != nil {
			return Result{}, fmt.Errorf("format Meet monitor event: %w", err)
		}
		_, err = s.jobs.Create(ctx, outbound.CreateRequest{
			IdempotencyKey: jobIdempotencyKey(
				snapshot.Meeting,
				snapshot.SessionID,
				snapshot.Sequence,
				change.participantID,
				change.changeType,
			),
			Text: text,
		})
		if err != nil {
			return Result{}, err
		}
		queued++
	}

	state := PersistedState{
		Meeting:           snapshot.Meeting,
		SessionID:         snapshot.SessionID,
		Sequence:          snapshot.Sequence,
		Participants:      snapshot.Participants,
		JoinedAt:          joinedAt,
		SnapshotHash:      snapshotHash,
		ExtensionVersion:  snapshot.ExtensionVersion,
		ForwardingEnabled: snapshot.ForwardingEnabled,
		LastHeartbeatAt:   now,
		UpdatedAt:         now,
	}
	if err := s.store.Save(ctx, state); err != nil {
		return Result{}, err
	}
	return s.result(status, snapshot.Sequence, now, true, queued), nil
}

func (s *Service) result(status string, sequence int64, now time.Time, online bool, queued int) Result {
	return Result{
		Status:            status,
		AcceptedSequence:  sequence,
		ServerTime:        now,
		MonitorOnline:     online,
		WhatsAppConnected: s.connected(),
		QueuedChanges:     queued,
	}
}

func normalizeSnapshot(snapshot Snapshot, meeting string, now time.Time) (Snapshot, string, error) {
	if snapshot.ProtocolVersion != 1 ||
		snapshot.Meeting != meeting ||
		!canonicalSessionID.MatchString(snapshot.SessionID) ||
		snapshot.Sequence < 1 ||
		snapshot.CapturedAt.Before(now.Add(-captureTimeWindow)) ||
		snapshot.CapturedAt.After(now.Add(captureTimeWindow)) ||
		strings.TrimSpace(snapshot.ExtensionVersion) == "" ||
		utf8.RuneCountInString(snapshot.ExtensionVersion) > 32 ||
		len(snapshot.Participants) > 500 {
		return Snapshot{}, "", ErrInvalidSnapshot
	}

	normalized := snapshot
	normalized.CapturedAt = snapshot.CapturedAt.UTC()
	normalized.Participants = append([]Participant(nil), snapshot.Participants...)
	seenIDs := make(map[string]struct{}, len(normalized.Participants))
	for i := range normalized.Participants {
		participant := &normalized.Participants[i]
		if strings.TrimSpace(participant.ID) == "" ||
			utf8.RuneCountInString(participant.ID) > 255 ||
			hasControlOrFormat(participant.ID) {
			return Snapshot{}, "", ErrInvalidSnapshot
		}
		if _, exists := seenIDs[participant.ID]; exists {
			return Snapshot{}, "", ErrInvalidSnapshot
		}
		seenIDs[participant.ID] = struct{}{}

		participant.Name = sanitizeMeetName(participant.Name)
		if participant.Name == "" || utf8.RuneCountInString(participant.Name) > 200 {
			return Snapshot{}, "", ErrInvalidSnapshot
		}
		if participant.Mic != "muted" && participant.Mic != "unmuted" {
			return Snapshot{}, "", ErrInvalidSnapshot
		}
	}
	sort.Slice(normalized.Participants, func(i, j int) bool {
		return normalized.Participants[i].ID < normalized.Participants[j].ID
	})

	encoded, err := json.Marshal(normalized)
	if err != nil {
		return Snapshot{}, "", fmt.Errorf("encode normalized Meet snapshot identity: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return normalized, hex.EncodeToString(sum[:]), nil
}

func hasControlOrFormat(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

func sanitizeMeetName(value string) string {
	var builder strings.Builder
	for _, r := range value {
		switch {
		case unicode.IsControl(r):
			builder.WriteByte(' ')
		case unicode.Is(unicode.Cf, r):
			continue
		default:
			builder.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(builder.String()), " ")
}

func isOnline(now, heartbeat time.Time) bool {
	return !now.After(heartbeat.Add(monitorOfflineAfter))
}

func participantJoinTimes(
	participants []Participant,
	previous map[string]time.Time,
	preserve bool,
	now time.Time,
) map[string]time.Time {
	result := make(map[string]time.Time, len(participants))
	now = now.UTC()
	for _, participant := range participants {
		joinedAt, exists := previous[participant.ID]
		if !preserve || !exists || joinedAt.IsZero() || joinedAt.After(now) {
			joinedAt = now
		}
		result[participant.ID] = joinedAt.UTC()
	}
	return result
}

func copyJoinTimes(source map[string]time.Time) map[string]time.Time {
	result := make(map[string]time.Time, len(source))
	for participantID, joinedAt := range source {
		result[participantID] = joinedAt
	}
	return result
}

type participantChange struct {
	participantID string
	changeType    string
	name          string
}

var changeTypeOrder = map[string]int{
	"join":        0,
	"leave":       1,
	"cam_on":      2,
	"cam_off":     3,
	"mic_muted":   4,
	"mic_unmuted": 5,
}

func diffParticipants(previous, current []Participant) []participantChange {
	oldByID := make(map[string]Participant, len(previous))
	newByID := make(map[string]Participant, len(current))
	for _, participant := range previous {
		oldByID[participant.ID] = participant
	}
	for _, participant := range current {
		newByID[participant.ID] = participant
	}

	changes := make([]participantChange, 0)
	for id, oldParticipant := range oldByID {
		newParticipant, exists := newByID[id]
		if !exists {
			if !suppressParticipantEvents(oldParticipant) {
				changes = append(changes, participantChange{id, "leave", oldParticipant.Name})
			}
			continue
		}
		if suppressParticipantEvents(oldParticipant) || suppressParticipantEvents(newParticipant) {
			continue
		}
		if oldParticipant.Cam != newParticipant.Cam {
			changeType := "cam_off"
			if newParticipant.Cam {
				changeType = "cam_on"
			}
			changes = append(changes, participantChange{id, changeType, newParticipant.Name})
		}
		if oldParticipant.Mic != newParticipant.Mic {
			changeType := "mic_unmuted"
			if newParticipant.Mic == "muted" {
				changeType = "mic_muted"
			}
			changes = append(changes, participantChange{id, changeType, newParticipant.Name})
		}
	}
	for id, participant := range newByID {
		if _, exists := oldByID[id]; !exists && !suppressParticipantEvents(participant) {
			changes = append(changes, participantChange{id, "join", participant.Name})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].participantID != changes[j].participantID {
			return changes[i].participantID < changes[j].participantID
		}
		return changeTypeOrder[changes[i].changeType] < changeTypeOrder[changes[j].changeType]
	})
	return changes
}

func suppressParticipantEvents(participant Participant) bool {
	return participant.Self ||
		strings.EqualFold(strings.TrimSpace(participant.Name), "ADHD SUPPORT GROUP")
}

func jobIdempotencyKey(meeting, session string, sequence int64, participantID, changeType string) string {
	encoded, _ := json.Marshal([]string{
		meeting,
		session,
		strconv.FormatInt(sequence, 10),
		participantID,
		changeType,
	})
	sum := sha256.Sum256(encoded)
	return "meet-state-" + hex.EncodeToString(sum[:])
}
