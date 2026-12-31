package native

import (
	"context"
	"net/http"
	"time"
)

// Healthy reports whether the runtime listening on addr (host:port, on
// this computer) answers GET /health with 200 within two seconds. A frozen
// runtime still accepts connections, so only an answer counts. No proxy,
// no redirects.
func Healthy(ctx context.Context, addr string) bool {
	c := &http.Client{
		Timeout:       2 * time.Second,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
