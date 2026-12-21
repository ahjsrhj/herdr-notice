package hc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	EventCreated    = "created"
	EventRestarted  = "restarted"
	EventLost       = "lost"
	EventFinished   = "finished"
	EventRemoved    = "removed"
	EventStatus     = "status"
	EventTurn       = "turn"
	EventTitle      = "title"
	EventLabels     = "labels"
	EventSize       = "size"
	EventKeep       = "keep"
	EventForeground = "foreground"
	EventDoc        = "doc"
)

// Snapshot is the first JSON line emitted by `hc events --json`.
type Snapshot struct {
	Channel   *uint32    `json:"channel"`
	Seq       uint64     `json:"seq"`
	Terminals []Terminal `json:"terminals"`
}

// Terminal mirrors the public hc 0.1.23 Terminal schema.
type Terminal struct {
	Address       string            `json:"address"`
	Argv          []string          `json:"argv"`
	Cols          int               `json:"cols"`
	CreatedMS     uint64            `json:"created_ms"`
	Cwd           string            `json:"cwd"`
	DieWithParent bool              `json:"die_with_parent"`
	ExitCode      *int              `json:"exit_code"`
	FinishedMS    *uint64           `json:"finished_ms"`
	FirstMessage  *FirstMessage     `json:"first_message,omitempty"`
	Foreground    *Foreground       `json:"foreground,omitempty"`
	Identity      string            `json:"identity"`
	Keep          bool              `json:"keep"`
	Labels        map[string]string `json:"labels"`
	Name          *string           `json:"name"`
	Notify        bool              `json:"notify"`
	Parent        *string           `json:"parent"`
	PasteGapMS    *uint64           `json:"paste_gap_ms,omitempty"`
	Pid           *int              `json:"pid,omitempty"`
	Reason        *string           `json:"reason"`
	Records       map[string]Status `json:"records,omitempty"`
	Reported      bool              `json:"reported"`
	Rm            bool              `json:"rm"`
	Rows          int               `json:"rows"`
	Screen        string            `json:"screen"`
	Signal        *int              `json:"signal"`
	State         string            `json:"state"`
	Status        *Status           `json:"status"`
	StatusMS      *uint64           `json:"status_ms"`
	Stop          *string           `json:"stop,omitempty"`
	Submit        *string           `json:"submit,omitempty"`
	Template      *string           `json:"template"`
	Title         string            `json:"title"`
	Turn          uint64            `json:"turn"`
}

func (t Terminal) IsLive() bool {
	return t.State == "live"
}

func (t Terminal) IsRemote() bool {
	return strings.Contains(t.Address, "/")
}

// Status mirrors one OSC 7501 record as reported by hc 0.1.23.
type Status struct {
	State    string  `json:"state"`
	Kind     *string `json:"kind,omitempty"`
	Progress *int    `json:"progress,omitempty"`
	App      string  `json:"app,omitempty"`
	Title    string  `json:"title,omitempty"`
	Msg      string  `json:"msg,omitempty"`
}

type Foreground struct {
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
	Name string   `json:"name"`
	Pid  int      `json:"pid"`
}

type FirstMessage struct {
	Sent    bool    `json:"sent"`
	Started *bool   `json:"started,omitempty"`
	Turn    *uint64 `json:"turn,omitempty"`
	Reason  *string `json:"reason,omitempty"`
}

// Event mirrors the params object of a JSON-RPC event notification.
type Event struct {
	Type     string    `json:"type"`
	Terminal string    `json:"terminal,omitempty"`
	Machine  string    `json:"machine,omitempty"`
	Seq      uint64    `json:"seq"`
	Data     EventData `json:"data"`
}

// EventData is a typed view over the event-specific `data` object. Terminal
// and Foreground are populated for created/restarted and foreground events;
// other events use the flat fields. Raw preserves the exact wire object.
type EventData struct {
	Raw        json.RawMessage `json:"-"`
	IsObject   bool            `json:"-"`
	Terminal   *Terminal       `json:"-"`
	Foreground *Foreground     `json:"-"`

	Status    *Status           `json:"status,omitempty"`
	HasStatus bool              `json:"-"`
	Records   map[string]Status `json:"records,omitempty"`
	Reported  *bool             `json:"reported,omitempty"`
	StatusMS  *uint64           `json:"status_ms,omitempty"`

	Turn  *uint64 `json:"turn,omitempty"`
	State *string `json:"state,omitempty"`

	Title string `json:"title,omitempty"`

	Labels map[string]string `json:"labels,omitempty"`
	Record *Terminal         `json:"record,omitempty"`

	Reason     *string `json:"reason,omitempty"`
	ExitCode   *int    `json:"exit_code,omitempty"`
	Signal     *int    `json:"signal,omitempty"`
	FinishedMS *uint64 `json:"finished_ms,omitempty"`

	Keep *bool `json:"keep,omitempty"`
	Cols *int  `json:"cols,omitempty"`
	Rows *int  `json:"rows,omitempty"`

	DocName string  `json:"name,omitempty"`
	Version *uint64 `json:"version,omitempty"`
}

type eventDataWire struct {
	Status     *Status           `json:"status,omitempty"`
	Records    map[string]Status `json:"records,omitempty"`
	Reported   *bool             `json:"reported,omitempty"`
	StatusMS   *uint64           `json:"status_ms,omitempty"`
	Turn       *uint64           `json:"turn,omitempty"`
	State      *string           `json:"state,omitempty"`
	Title      string            `json:"title,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Record     *Terminal         `json:"record,omitempty"`
	Reason     *string           `json:"reason,omitempty"`
	ExitCode   *int              `json:"exit_code,omitempty"`
	Signal     *int              `json:"signal,omitempty"`
	FinishedMS *uint64           `json:"finished_ms,omitempty"`
	Keep       *bool             `json:"keep,omitempty"`
	Cols       *int              `json:"cols,omitempty"`
	Rows       *int              `json:"rows,omitempty"`
	Name       string            `json:"name,omitempty"`
	Version    *uint64           `json:"version,omitempty"`
}

func (d *EventData) UnmarshalJSON(data []byte) error {
	decoded, err := decodeEventData("", data)
	if err != nil {
		return err
	}
	*d = decoded
	return nil
}

func (d EventData) MarshalJSON() ([]byte, error) {
	if len(d.Raw) > 0 {
		return d.Raw, nil
	}
	if d.Terminal != nil {
		return json.Marshal(d.Terminal)
	}
	if d.Foreground != nil {
		return json.Marshal(d.Foreground)
	}
	if d.DocName != "" || d.Version != nil {
		var version uint64
		if d.Version != nil {
			version = *d.Version
		}
		return json.Marshal(struct {
			Name    string `json:"name"`
			Version uint64 `json:"version"`
		}{Name: d.DocName, Version: version})
	}
	if d.HasStatus && d.Status == nil {
		m := map[string]any{"status": nil}
		if d.Records != nil {
			m["records"] = d.Records
		}
		if d.Reported != nil {
			m["reported"] = *d.Reported
		}
		if d.StatusMS != nil {
			m["status_ms"] = *d.StatusMS
		}
		return json.Marshal(m)
	}
	return json.Marshal(eventDataWire{
		Status:     d.Status,
		Records:    d.Records,
		Reported:   d.Reported,
		StatusMS:   d.StatusMS,
		Turn:       d.Turn,
		State:      d.State,
		Title:      d.Title,
		Labels:     d.Labels,
		Record:     d.Record,
		Reason:     d.Reason,
		ExitCode:   d.ExitCode,
		Signal:     d.Signal,
		FinishedMS: d.FinishedMS,
		Keep:       d.Keep,
		Cols:       d.Cols,
		Rows:       d.Rows,
		Name:       d.DocName,
		Version:    d.Version,
	})
}

func (e *Event) UnmarshalJSON(data []byte) error {
	var wire struct {
		Type     string          `json:"type"`
		Terminal string          `json:"terminal"`
		Machine  string          `json:"machine"`
		Seq      *uint64         `json:"seq"`
		Data     json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Type == "" {
		return errors.New("hc event: missing type")
	}
	if wire.Seq == nil {
		return errors.New("hc event: missing seq")
	}
	if len(wire.Data) == 0 {
		return errors.New("hc event: missing data")
	}
	decoded, err := decodeEventData(wire.Type, wire.Data)
	if err != nil {
		return fmt.Errorf("hc event %q: %w", wire.Type, err)
	}
	e.Type = wire.Type
	e.Terminal = wire.Terminal
	e.Machine = wire.Machine
	e.Seq = *wire.Seq
	e.Data = decoded
	return nil
}

func decodeEventData(eventType string, data []byte) (EventData, error) {
	trimmed := bytes.TrimSpace(data)
	d := EventData{Raw: append([]byte(nil), trimmed...)}
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if eventType == EventRemoved {
			d.IsObject = true
			return d, nil
		}
		if eventType == "" || !isKnownEventType(eventType) {
			return d, nil
		}
		return d, errors.New("data must be an object")
	}

	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		if eventType == "" || !isKnownEventType(eventType) {
			return d, nil
		}
		return d, errors.New("data must be an object")
	}
	d.IsObject = true

	terminalShape := eventType == "" || eventType == EventCreated || eventType == EventRestarted || !isKnownEventType(eventType)
	if terminalShape && hasKey(object, "address") && hasKey(object, "state") {
		var terminal Terminal
		if err := json.Unmarshal(trimmed, &terminal); err != nil {
			if eventType != "" && !isKnownEventType(eventType) {
				return d, nil
			}
			return EventData{}, fmt.Errorf("decode terminal: %w", err)
		}
		if terminal.Address == "" {
			if eventType != "" && !isKnownEventType(eventType) {
				return d, nil
			}
			return EventData{}, errors.New("terminal address is required")
		}
		d.Terminal = &terminal
		return d, nil
	}
	foregroundShape := eventType == "" || eventType == EventForeground || !isKnownEventType(eventType)
	if foregroundShape && hasKey(object, "pid") && hasKey(object, "argv") && hasKey(object, "cwd") && hasKey(object, "name") {
		var foreground Foreground
		if err := json.Unmarshal(trimmed, &foreground); err != nil {
			if eventType != "" && !isKnownEventType(eventType) {
				return d, nil
			}
			return EventData{}, fmt.Errorf("decode foreground: %w", err)
		}
		d.Foreground = &foreground
		return d, nil
	}
	docShape := eventType == "" || eventType == EventDoc || !isKnownEventType(eventType)
	if docShape && hasKey(object, "version") && hasKey(object, "name") {
		var doc struct {
			Name    string  `json:"name"`
			Version *uint64 `json:"version"`
		}
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			if eventType != "" && !isKnownEventType(eventType) {
				return d, nil
			}
			return EventData{}, fmt.Errorf("decode doc: %w", err)
		}
		if doc.Version == nil {
			if eventType != "" && !isKnownEventType(eventType) {
				return d, nil
			}
			return EventData{}, errors.New("doc version is null")
		}
		d.DocName = doc.Name
		d.Version = doc.Version
		return d, nil
	}

	var alias struct {
		Status     *Status           `json:"status"`
		Records    map[string]Status `json:"records"`
		Reported   *bool             `json:"reported"`
		StatusMS   *uint64           `json:"status_ms"`
		Turn       *uint64           `json:"turn"`
		State      *string           `json:"state"`
		Title      string            `json:"title"`
		Labels     map[string]string `json:"labels"`
		Reason     *string           `json:"reason"`
		ExitCode   *int              `json:"exit_code"`
		Signal     *int              `json:"signal"`
		FinishedMS *uint64           `json:"finished_ms"`
		Keep       *bool             `json:"keep"`
		Cols       *int              `json:"cols"`
		Rows       *int              `json:"rows"`
		Record     *Terminal         `json:"record"`
	}
	if err := json.Unmarshal(trimmed, &alias); err != nil {
		if eventType == "" || !isKnownEventType(eventType) {
			return d, nil
		}
		return EventData{}, err
	}

	d.Status = alias.Status
	d.HasStatus = hasKey(object, "status")
	d.Records = alias.Records
	d.Reported = alias.Reported
	d.StatusMS = alias.StatusMS
	d.Turn = alias.Turn
	d.State = alias.State
	d.Title = alias.Title
	d.Labels = alias.Labels
	d.Reason = alias.Reason
	d.ExitCode = alias.ExitCode
	d.Signal = alias.Signal
	d.FinishedMS = alias.FinishedMS
	d.Keep = alias.Keep
	d.Cols = alias.Cols
	d.Rows = alias.Rows
	d.Record = alias.Record

	if eventType == EventStatus && d.Status != nil && d.Status.State == "" {
		return EventData{}, errors.New("status.state is required")
	}
	if eventType == EventCreated || eventType == EventRestarted {
		return EventData{}, errors.New("data must be a terminal")
	}
	if eventType == EventForeground {
		return EventData{}, errors.New("data must be a foreground object")
	}
	if eventType == EventDoc {
		return EventData{}, errors.New("data must be a document object")
	}
	if !isKnownEventType(eventType) {
		return d, nil
	}
	if err := validateEventDataKeys(eventType, object); err != nil {
		return EventData{}, err
	}
	return d, nil
}

func validateEventDataKeys(eventType string, object map[string]json.RawMessage) error {
	require := func(key string) error {
		if !hasKey(object, key) {
			return fmt.Errorf("missing %q", key)
		}
		if bytes.Equal(bytes.TrimSpace(object[key]), []byte("null")) {
			return fmt.Errorf("%q must not be null", key)
		}
		return nil
	}

	switch eventType {
	case EventStatus:
		if !hasKey(object, "status") {
			return errors.New("missing \"status\"")
		}
	case EventTurn:
		return require("turn")
	case EventTitle:
		return require("title")
	case EventLabels:
		return require("labels")
	case EventFinished, EventLost:
		return require("reason")
	case EventKeep:
		return require("keep")
	case EventSize:
		if err := require("cols"); err != nil {
			return err
		}
		return require("rows")
	}
	return nil
}

func isKnownEventType(eventType string) bool {
	switch eventType {
	case EventCreated, EventRestarted, EventLost, EventFinished, EventRemoved,
		EventStatus, EventTurn, EventTitle, EventLabels, EventSize, EventKeep,
		EventForeground, EventDoc:
		return true
	default:
		return false
	}
}

func hasKey(object map[string]json.RawMessage, key string) bool {
	_, ok := object[key]
	return ok
}
