package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/hobkeep/hobkeep/internal/apikey"
)

// gatewayControlFields are request-body fields that make an OpenAI-compatible
// gateway such as LiteLLM call a model other than "model", or reach somewhere other than
// the configured runtime: fallback lists, client-supplied endpoints and
// credentials, per-request model lists. Any of them would let a scoped key
// escape its scope, so the edge refuses them. v0.1 has no gateway (the edge
// talks to llama-swap), so this is defence in depth. Our own gateway (v0.4) will
// replace this denylist with an allowlist it controls end to end.
var gatewayControlFields = []string{
	"fallbacks", "context_window_fallbacks", "content_policy_fallbacks", "disable_fallbacks",
	"api_base", "base_url", "api_key", "api_version", "organization", "deployment_id",
	"user_config", "model_list", "router_settings", "extra_body", "extra_headers",
	"mock_response", "mock_tool_calls", "mock_testing_fallbacks", "mock_timeout",
	"guardrails", "custom_llm_provider", "input_cost_per_token", "output_cost_per_token",
}

var gatewayControlPrefixes = []string{"litellm_", "aws_", "vertex_", "azure_", "mock_"}

func controlField(k string) bool {
	k = strings.ToLower(k)
	for _, f := range gatewayControlFields {
		if k == f {
			return true
		}
	}
	for _, p := range gatewayControlPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// checkBody reads a JSON request body, enforces the model scope and puts
// the body back for the upstream. It returns a non-zero status to refuse.
//
// The body is parsed as a stream of top-level keys rather than into a
// struct: encoding/json matches keys case-insensitively and keeps the last
// duplicate, and the gateway's parser may differ. Exactly one key may fold
// to "model", and it must be spelt "model", so the edge and the gateway
// cannot disagree on which model was asked for.
func (s *Server) checkBody(r *http.Request, rec apikey.Record) (model string, code int, reason, msg string) {
	ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || ct != "application/json" {
		return "", http.StatusUnsupportedMediaType, "bad_content_type", "send application/json"
	}
	if r.ContentLength > s.cfg.MaxBodyBytes {
		return "", http.StatusRequestEntityTooLarge, "body_too_large", "request body too large"
	}
	body, err := readLimited(r.Body, s.cfg.MaxBodyBytes)
	_ = r.Body.Close()
	if errors.Is(err, errTooLarge) {
		return "", http.StatusRequestEntityTooLarge, "body_too_large", "request body too large"
	}
	if err != nil {
		return "", http.StatusBadRequest, "bad_body", "could not read body"
	}
	model, code, reason, msg = modelFromBody(body)
	if code != 0 {
		return "", code, reason, msg
	}
	if !rec.AllowsModel(model) {
		return "", http.StatusForbidden, "model_scope", "this key may not use that model"
	}
	r.Body = ioNopCloser(body)
	r.ContentLength = int64(len(body))
	r.Header.Del("Transfer-Encoding")
	r.TransferEncoding = nil
	return model, 0, "", ""
}

// modelFromBody returns the model a request asks for, or a refusal.
func modelFromBody(body []byte) (string, int, string, string) {
	bad := func(msg string) (string, int, string, string) {
		return "", http.StatusBadRequest, "bad_body", msg
	}
	if !json.Valid(body) {
		return bad("body is not valid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return bad("body must be a JSON object")
	}
	model, seen := "", 0
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return bad("body is not valid JSON")
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return bad("body is not valid JSON")
		}
		if controlField(k) {
			return "", http.StatusBadRequest, "control_field", "field " + strconvQuote(k) + " is not allowed through hobkeep-edge"
		}
		if strings.EqualFold(k, "model") {
			seen++
			if k != "model" || json.Unmarshal(v, &model) != nil {
				return bad(`"model" must be a string`)
			}
		}
	}
	if seen != 1 {
		return bad(`body must name exactly one "model"`)
	}
	if !apikey.ValidModel(model) || model == apikey.All {
		return bad("invalid model name")
	}
	return model, 0, "", ""
}

func strconvQuote(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	b, _ := json.Marshal(s)
	return string(b)
}

var errTooLarge = errors.New("too large")

func readLimited(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errTooLarge
	}
	return b, nil
}

func ioNopCloser(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }
