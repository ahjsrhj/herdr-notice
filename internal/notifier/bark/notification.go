package bark

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type Level string

const (
	LevelActive        Level = "active"
	LevelTimeSensitive Level = "timeSensitive"
	LevelPassive       Level = "passive"
	LevelCritical      Level = "critical"
)

// NotificationAudit carries non-payload metadata used for structured delivery
// audit logs. It is never serialized into the Bark request.
type NotificationAudit struct {
	Terminal        string
	Machine         string    // raw, untruncated source machine identifier
	Timestamp       time.Time // notification build time
	Kind            string
	State           string
	Title           string
	SilentAge       time.Duration
	LastActivityAge time.Duration
	TriggerReason   string
}

// Notification is the structured notification payload shared with the engine.
// MessageID is internal only and is never sent to Bark.
type Notification struct {
	MessageID string             `json:"-"`
	Audit     *NotificationAudit `json:"-"`

	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Body     string `json:"body"`
	Group    string `json:"group,omitempty"`
	Level    Level  `json:"level"`
	// Sound intentionally has no omitempty: an empty string means mute.
	Sound string `json:"sound"`

	Icon      string `json:"icon,omitempty"`
	URL       string `json:"url,omitempty"`
	Image     string `json:"image,omitempty"`
	Badge     *int   `json:"badge,omitempty"`
	TTL       *int   `json:"ttl,omitempty"`
	Volume    string `json:"volume,omitempty"`
	Call      string `json:"call,omitempty"`
	AutoCopy  string `json:"autoCopy,omitempty"`
	Copy      string `json:"copy,omitempty"`
	IsArchive string `json:"isArchive,omitempty"`
}

type priority int

const (
	priorityPassive priority = iota
	priorityActive
	priorityUrgent
)

func (n Notification) normalize() (Notification, error) {
	if strings.TrimSpace(n.Title) == "" {
		return Notification{}, errors.New("bark: notification title must not be empty")
	}
	if strings.TrimSpace(n.Body) == "" {
		return Notification{}, errors.New("bark: notification body must not be empty")
	}
	if n.Level == "" {
		n.Level = LevelActive
	}
	if !isValidLevel(n.Level) {
		return Notification{}, fmt.Errorf("bark: invalid notification level %q", n.Level)
	}
	return n, nil
}

func isValidLevel(level Level) bool {
	switch level {
	case LevelActive, LevelTimeSensitive, LevelPassive, LevelCritical:
		return true
	default:
		return false
	}
}

func priorityFor(level Level) priority {
	switch level {
	case LevelTimeSensitive, LevelCritical:
		return priorityUrgent
	case LevelPassive:
		return priorityPassive
	default:
		return priorityActive
	}
}

type pushPayload struct {
	DeviceKey string `json:"device_key"`
	Notification
}
