package observe

import (
	"encoding/json"
	"net/http"
)

const errorSniffLimit = 4 << 10

// Middleware tracks requests to the given paths (path → API name, e.g.
// "/v1/chat/completions" → "openai"). Other paths pass through untouched. Each
// tracked request carries a [Tracker] in its context; the response status and,
// for non-2xx JSON responses, the error message are captured automatically.
func Middleware(rec *Recorder, paths map[string]string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if rec == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			api, ok := paths[r.URL.Path]
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			t := rec.Start(api, r.URL.Path, ClientFromUserAgent(r.UserAgent()))
			sw := &statusWriter{ResponseWriter: w}
			defer func() {
				status := sw.status
				if status == 0 {
					status = http.StatusOK
				}
				if status >= 400 {
					if typ, msg := parseError(sw.errBody); msg != "" || typ != "" {
						t.Error(typ, msg)
					}
				}
				t.Finish(status, r.Context().Err() != nil)
			}()
			next.ServeHTTP(sw, r.WithContext(WithTracker(r.Context(), t)))
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	status  int
	errBody []byte
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.status >= 400 && len(w.errBody) < errorSniffLimit {
		n := min(len(b), errorSniffLimit-len(w.errBody))
		w.errBody = append(w.errBody, b[:n]...)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap supports http.ResponseController.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// parseError extracts an error from an OpenAI ({"error":{"type","message"}})
// or Ollama ({"error":"message"}) error body.
func parseError(body []byte) (errType, message string) {
	if len(body) == 0 {
		return "", ""
	}
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil || len(env.Error) == 0 {
		return "", ""
	}
	var detail struct {
		Type    string  `json:"type"`
		Message string  `json:"message"`
		Code    *string `json:"code"`
	}
	if json.Unmarshal(env.Error, &detail) == nil {
		if detail.Code != nil && *detail.Code != "" {
			return *detail.Code, detail.Message
		}
		return detail.Type, detail.Message
	}
	var msg string
	if json.Unmarshal(env.Error, &msg) == nil {
		return "error", msg
	}
	return "", ""
}
