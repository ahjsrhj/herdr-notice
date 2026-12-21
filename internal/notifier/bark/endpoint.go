package bark

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// Endpoint describes one Bark destination. The API key is sent in the JSON
// body and is never placed in the URL.
type Endpoint struct {
	Name      string
	Server    string
	DeviceKey string
	Enabled   bool
}

func validateEndpoints(endpoints []Endpoint) error {
	names := make(map[string]int, len(endpoints))
	enabled := 0
	for i, ep := range endpoints {
		if strings.TrimSpace(ep.Name) == "" {
			return fmt.Errorf("bark: endpoint[%d]: name must not be empty", i)
		}
		if hasControl(ep.Name) {
			return fmt.Errorf("bark: endpoint[%d]: name must not contain control characters", i)
		}
		if first, exists := names[ep.Name]; exists {
			return fmt.Errorf("bark: endpoint[%d]: duplicate name %q (first at endpoint[%d])", i, ep.Name, first)
		}
		names[ep.Name] = i
		if err := validateServer(ep.Server); err != nil {
			return fmt.Errorf("bark: endpoint %q: server %s", ep.Name, err)
		}
		if err := validateDeviceKey(ep.DeviceKey); err != nil {
			return fmt.Errorf("bark: endpoint %q: device_key %s", ep.Name, err)
		}
		if ep.Enabled {
			enabled++
		}
	}
	if enabled == 0 {
		return errors.New("bark: at least one endpoint must be enabled")
	}
	return nil
}

func validateServer(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("must not be empty")
	}
	if hasControl(raw) {
		return errors.New("must not contain control characters")
	}
	for _, r := range raw {
		if unicode.IsSpace(r) {
			return errors.New("must not contain whitespace")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("must be a valid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return errors.New("must use http or https")
	}
	if u.Host == "" {
		return errors.New("must include a host")
	}
	if u.User != nil {
		return errors.New("must not contain a username or password")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return errors.New("must not contain a query string")
	}
	if u.Fragment != "" {
		return errors.New("must not contain a fragment")
	}
	return nil
}

func validateDeviceKey(key string) error {
	if key == "" {
		return errors.New("must not be empty")
	}
	if strings.TrimSpace(key) != key {
		return errors.New("must not have leading or trailing whitespace")
	}
	for _, r := range key {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("must not contain whitespace or control characters")
		}
	}
	if strings.Contains(key, "://") || strings.ContainsAny(key, "/?#") {
		return errors.New("must be an API key, not a URL")
	}
	return nil
}

func endpointPushURL(server string) (string, error) {
	if err := validateServer(server); err != nil {
		return "", err
	}
	u, err := url.Parse(server)
	if err != nil {
		return "", errors.New("invalid server URL")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = strings.TrimRight(u.Path, "/") + "/push"
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String(), nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
