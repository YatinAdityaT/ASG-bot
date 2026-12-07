package meetmonitor

import (
	"context"
	"errors"
	"time"

	"whatsappBot/outbound"
)

var (
	ErrInvalidSnapshot        = errors.New("invalid Meet snapshot")
	ErrSequenceConflict       = errors.New("Meet snapshot sequence conflict")
	ErrNotSeen                = errors.New("Meet monitor not seen")
	ErrInvalidMessage         = errors.New("invalid Meet message")
	ErrMessageQueueFull       = errors.New("Meet message queue is full")
	ErrInvalidAttendanceRange = errors.New("invalid attendance range")
)

type Participant struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Cam  bool   `json:"cam"`
	Mic  string `json:"mic"`
	Self bool   `json:"self"`
	Host bool   `json:"host"`
}

type Snapshot struct {
	ProtocolVersion   int           `json:"protocolVersion"`
	Meeting           string        `json:"meeting"`
	SessionID         string        `json:"sessionId"`
	Sequence          int64         `json:"sequence"`
	CapturedAt        time.Time     `json:"capturedAt"`
	ExtensionVersion  string        `json:"extensionVersion"`
	ForwardingEnabled bool          `json:"forwardingEnabled"`
	Participants      []Participant `json:"participants"`
}

type Result struct {
	Status            string    `json:"status"`
	AcceptedSequence  int64     `json:"acceptedSequence"`
	ServerTime        time.Time `json:"serverTime"`
	MonitorOnline     bool      `json:"monitorOnline"`
	WhatsAppConnected bool      `json:"whatsAppConnected"`
	QueuedChanges     int       `json:"queuedChanges"`
}

type PersistedState struct {
	Meeting           string
	SessionID         string
	Sequence          int64
	Participants      []Participant
	JoinedAt          map[string]time.Time
	SnapshotHash      string
	ExtensionVersion  string
	ForwardingEnabled bool
	LastHeartbeatAt   time.Time
	UpdatedAt         time.Time
}

type Status struct {
	BotOnline         bool
	WhatsAppConnected bool
	MonitorState      string
	LastHeartbeatAt   *time.Time
	Meeting           string
	Participants      int
	ForwardingEnabled bool
	ExtensionVersion  string
}

type Message struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
}

type CallRoster struct {
	MonitorState string
	Participants []Participant
	JoinedAt     map[string]time.Time
}

type AttendanceSpan struct {
	ID            int64
	ParticipantID string
	MeetName      string
	Name          string
	Username      string
	JoinedAt      time.Time
	LeftAt        *time.Time
	EndReason     string
}

type AttendanceMediaSpan struct {
	ID            int64
	ParticipantID string
	MeetName      string
	Name          string
	Username      string
	Kind          string
	State         string
	StartedAt     time.Time
	EndedAt       *time.Time
	EndReason     string
}

type MonitorAvailabilitySpan struct {
	StartedAt time.Time
	EndedAt   *time.Time
}

type StateStore interface {
	Load(context.Context, string) (PersistedState, error)
	Save(context.Context, PersistedState) error
	ListAttendance(context.Context, string, time.Time, time.Time) ([]AttendanceSpan, error)
	ListAttendanceMedia(context.Context, string, time.Time, time.Time) ([]AttendanceMediaSpan, error)
	ListMonitorAvailability(context.Context, string, time.Time, time.Time) ([]MonitorAvailabilitySpan, error)
}

type JobCreator interface {
	Create(context.Context, outbound.CreateRequest) (*outbound.Job, error)
}
