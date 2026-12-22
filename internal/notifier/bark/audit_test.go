package bark

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDeliveryAuditLog(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		wantResult string
		wantError  bool
	}{
		{name: "sent", statusCode: http.StatusOK, wantResult: "sent"},
		{name: "failed", statusCode: http.StatusInternalServerError, wantResult: "failed", wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.statusCode)
			}))
			defer server.Close()

			var logBuf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
			deviceKey := "fixture-value-123"
			const privatePath = "/private-bark-path"
			client := newTestClient(t, []Endpoint{{
				Name:      "primary",
				Server:    server.URL + privatePath,
				DeviceKey: deviceKey,
				Enabled:   true,
			}}, Options{
				Logger:      logger,
				MaxAttempts: 1,
				NoBackoff:   true,
			})

			notification := testNotification("audit title", LevelTimeSensitive)
			notification.MessageID = "audit-message"
			notification.Audit = &NotificationAudit{
				Terminal:        "t79",
				Kind:            "stuck",
				State:           "working",
				Title:           notification.Title,
				SilentAge:       75 * time.Second,
				LastActivityAge: 75 * time.Second,
				TriggerReason:   "screen_unchanged_after_confirmation",
			}
			err := client.Notify(context.Background(), notification)
			if test.wantError && err == nil {
				t.Fatal("Notify() error = nil, want failure")
			}
			if !test.wantError && err != nil {
				t.Fatalf("Notify() error = %v", err)
			}

			output := logBuf.String()
			for _, want := range []string{
				"notification delivery audit",
				"message_id=audit-message",
				"terminal=t79",
				"kind=stuck",
				"state=working",
				"silent_age=1m15s",
				"last_activity_age=1m15s",
				"trigger_reason=screen_unchanged_after_confirmation",
				"result=" + test.wantResult,
			} {
				if !strings.Contains(output, want) {
					t.Fatalf("audit log missing %q:\n%s", want, output)
				}
			}
			for _, privateValue := range []string{deviceKey, server.URL, privatePath} {
				if strings.Contains(output, privateValue) {
					t.Fatalf("audit log leaked %q:\n%s", privateValue, output)
				}
			}
		})
	}
}
