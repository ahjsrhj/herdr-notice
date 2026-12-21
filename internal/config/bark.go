package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// NormalizeBarkEndpoint accepts either a pure Bark API key or a complete Bark
// URL. A pure key uses the official Bark server.
func NormalizeBarkEndpoint(raw string) (BarkEndpoint, error) {
	return NormalizeBarkEndpointWithServer(raw, DefaultBarkServer)
}

// NormalizeBarkEndpointWithServer is NormalizeBarkEndpoint with an explicit
// server used when raw is a pure API key.
func NormalizeBarkEndpointWithServer(raw, defaultServer string) (BarkEndpoint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return BarkEndpoint{}, errors.New("bark endpoint: must not be empty")
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return BarkEndpoint{}, errors.New("bark endpoint: invalid URL")
		}
		if err := validateURLBase(u); err != nil {
			return BarkEndpoint{}, fmt.Errorf("bark endpoint: %w", err)
		}

		path := strings.TrimRight(u.EscapedPath(), "/")
		if path == "" {
			return BarkEndpoint{}, errors.New("bark endpoint: URL must include an API key")
		}
		slash := strings.LastIndex(path, "/")
		keyEscaped := path[slash+1:]
		if keyEscaped == "" {
			return BarkEndpoint{}, errors.New("bark endpoint: URL must include an API key")
		}
		key, err := url.PathUnescape(keyEscaped)
		if err != nil {
			return BarkEndpoint{}, errors.New("bark endpoint: invalid API key encoding")
		}
		if err := validateDeviceKey(key); err != nil {
			return BarkEndpoint{}, fmt.Errorf("bark endpoint: API key %s", err.Error())
		}

		parentPath := ""
		if slash > 0 {
			parentPath = strings.TrimRight(path[:slash], "/")
		}
		server := strings.ToLower(u.Scheme) + "://" + u.Host + parentPath
		if err := validateBarkServer(server); err != nil {
			return BarkEndpoint{}, fmt.Errorf("bark endpoint: server %s", err.Error())
		}
		return BarkEndpoint{
			Server:    server,
			DeviceKey: key,
			Enabled:   true,
		}, nil
	}

	if err := validateDeviceKey(raw); err != nil {
		return BarkEndpoint{}, fmt.Errorf("bark endpoint: API key %s", err.Error())
	}
	server := strings.TrimRight(strings.TrimSpace(defaultServer), "/")
	if server == "" {
		server = DefaultBarkServer
	}
	if err := validateBarkServer(server); err != nil {
		return BarkEndpoint{}, fmt.Errorf("bark endpoint: server %s", err.Error())
	}
	return BarkEndpoint{
		Server:    server,
		DeviceKey: raw,
		Enabled:   true,
	}, nil
}

func parseServerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("must be a valid URL")
	}
	if err := validateURLBase(u); err != nil {
		return nil, err
	}
	return u, nil
}

func validateURLBase(u *url.URL) error {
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
	if u.Opaque != "" {
		return errors.New("must be an absolute URL")
	}
	return nil
}
