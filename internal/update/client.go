package update

import (
	"net/http"
	"runtime"
	"time"
)

// UserAgent is what every request to the release source says about this
// install: its version and platform, nothing else (ADR 0060).
func UserAgent(version string) string {
	return "icaro/" + version + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
}

// Client returns an HTTP client whose requests carry UserAgent(version).
func Client(version string, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: uaTransport{ua: UserAgent(version), base: http.DefaultTransport}}
}

type uaTransport struct {
	ua   string
	base http.RoundTripper
}

func (t uaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", t.ua)
	return t.base.RoundTrip(r)
}
