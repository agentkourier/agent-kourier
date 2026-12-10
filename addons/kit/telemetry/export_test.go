package telemetry

import (
	"errors"
	"fmt"
	"net/url"
	"testing"
)

func TestExportClassOfTheExporterTimeoutAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"retry time elapsed", errors.New("traces export: max retry time elapsed: retry-able request failure: body: x"), "http_retryable"},
		{"retry would pass the limit", errors.New("traces export: max retry time would elapse: retry-able request failure: body: x"), "http_retryable"},
		{"request stopped by the export timeout", fmt.Errorf("traces export: %w", &url.Error{Op: "Post", URL: "http://collector", Err: errors.New("exporter export timeout")}), "timeout"},
		{"retries ended by the export timeout", errors.New("traces export: exporter export timeout: retry-able request failure: body: x"), "timeout"},
		{"body that imitates the timeout", errors.New("traces export: max retry time elapsed: retry-able request failure: body: exporter export timeout: "), "http_retryable"},
		{"unknown", errors.New("something else"), "error"},
	} {
		if got := exportClass(tc.err); got != tc.want {
			t.Errorf("%s: class = %s, want %s", tc.name, got, tc.want)
		}
	}
}
