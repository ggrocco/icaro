package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"icaro/internal/service"
	"icaro/internal/service/chatsvc"
)

// RegisterChats mounts the assistant's endpoints. Reading and following a
// chat needs read scope; talking to it, editing its draft and deciding its
// gated calls need write scope (and, from a browser, the CSRF header).
func RegisterChats(s *Server, cs *chatsvc.Service) {
	h := &chatHandlers{s: s, cs: cs}
	m := s.Mux()
	m.Handle("GET /api/v1/chats", s.Auth(service.ScopeRead, h.list))
	m.Handle("POST /api/v1/chats", s.Auth(service.ScopeWrite, h.create))
	m.Handle("GET /api/v1/chats/{id}", s.Auth(service.ScopeRead, h.get))
	m.Handle("DELETE /api/v1/chats/{id}", s.Auth(service.ScopeWrite, h.remove))
	m.Handle("POST /api/v1/chats/{id}/messages", s.Auth(service.ScopeWrite, h.send))
	m.Handle("POST /api/v1/chats/{id}/messages/{msg}/retry", s.Auth(service.ScopeWrite, h.retry))
	m.Handle("POST /api/v1/chats/{id}/cancel", s.Auth(service.ScopeWrite, h.cancel))
	m.Handle("PUT /api/v1/chats/{id}/draft", s.Auth(service.ScopeWrite, h.draft))
	m.Handle("POST /api/v1/chats/{id}/apply", s.Auth(service.ScopeWrite, h.apply))
	m.Handle("POST /api/v1/chats/{id}/approvals/{approval}/approve", s.Auth(service.ScopeWrite, h.decide(true)))
	m.Handle("POST /api/v1/chats/{id}/approvals/{approval}/decline", s.Auth(service.ScopeWrite, h.decide(false)))
	m.Handle("GET /api/v1/chats/{id}/events", s.Auth(service.ScopeRead, h.events))
	// Assistant memory (ADR 0036).
	m.Handle("GET /api/v1/chats/{id}/memories", s.Auth(service.ScopeRead, h.memories))
	m.Handle("DELETE /api/v1/chats/{id}/memories/{memory}", s.Auth(service.ScopeWrite, h.removeMemory))
	m.Handle("POST /api/v1/chats/{id}/distill", s.Auth(service.ScopeWrite, h.distill))
	m.Handle("GET /api/v1/assistant/stats", s.Auth(service.ScopeRead, h.stats))
	m.Handle("GET /api/v1/assistant/notes", s.Auth(service.ScopeRead, h.notes))
}

type chatHandlers struct {
	s  *Server
	cs *chatsvc.Service
}

func (h *chatHandlers) fail(w http.ResponseWriter, err error) { h.s.WriteError(w, err) }

func (h *chatHandlers) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.cs.List(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"chats": out})
}

func (h *chatHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in chatsvc.CreateRequest
	if err := ReadJSON(r, &in); err != nil {
		h.fail(w, err)
		return
	}
	d, err := h.cs.Create(r.Context(), in, actor(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, d)
}

func (h *chatHandlers) get(w http.ResponseWriter, r *http.Request) {
	d, err := h.cs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, d)
}

func (h *chatHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.cs.Delete(r.Context(), r.PathValue("id")); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *chatHandlers) send(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if err := ReadJSON(r, &in); err != nil {
		h.fail(w, err)
		return
	}
	msgs, err := h.cs.Send(r.Context(), r.PathValue("id"), in.Text, actor(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]any{"messages": msgs})
}

func (h *chatHandlers) retry(w http.ResponseWriter, r *http.Request) {
	msgs, err := h.cs.Retry(r.Context(), r.PathValue("id"), r.PathValue("msg"), actor(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]any{"messages": msgs})
}

func (h *chatHandlers) cancel(w http.ResponseWriter, r *http.Request) {
	if err := h.cs.Cancel(r.Context(), r.PathValue("id")); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *chatHandlers) draft(w http.ResponseWriter, r *http.Request) {
	var in struct {
		YAML string `json:"yaml"`
	}
	if err := ReadJSON(r, &in); err != nil {
		h.fail(w, err)
		return
	}
	d, err := h.cs.PutDraft(r.Context(), r.PathValue("id"), in.YAML)
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, d)
}

// apply saves the editor's document as a workflow version attributed to
// the person via this chat.
func (h *chatHandlers) apply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		YAML string `json:"yaml"`
	}
	if err := ReadJSON(r, &in); err != nil {
		h.fail(w, err)
		return
	}
	wf, err := h.cs.Apply(r.Context(), r.PathValue("id"), in.YAML, actor(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, wf)
}

func (h *chatHandlers) decide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, err := h.cs.Decide(r.Context(), r.PathValue("id"), r.PathValue("approval"), approve, actor(r))
		if err != nil {
			h.fail(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, a)
	}
}

// events streams a chat's log as Server-Sent Events, from ?offset= (or
// the Last-Event-ID header a reconnecting browser sends):
//
//	event: entry   id: <offset after it>   data: one log entry
//	event: resync  data: {}   (the client fell behind; reconnect with the last id)
//
// The log is the source of truth; the bus only says it grew.
func (h *chatHandlers) events(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	offset := int64(0)
	for _, v := range []string{r.Header.Get("Last-Event-ID"), r.URL.Query().Get("offset")} {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			offset = n
		}
	}
	if _, _, err := h.cs.Entries(r.Context(), id, offset); err != nil {
		h.fail(w, err)
		return
	}
	sub := h.cs.Subscribe(id)
	defer sub.Cancel()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flush := func() bool {
		for {
			entries, next, err := h.cs.Entries(r.Context(), id, offset)
			if err != nil {
				return false
			}
			if len(entries) == 0 {
				return true
			}
			for _, e := range entries {
				// The id is the offset after the entry: a reconnecting
				// client resumes there and never sees an entry twice.
				if _, err := fmt.Fprintf(w, "event: entry\nid: %d\ndata: %s\n\n", e.Next, e.Data); err != nil {
					return false
				}
			}
			offset = next
			if rc.Flush() != nil {
				return false
			}
		}
	}
	if !flush() {
		return
	}
	keepAlive := time.NewTicker(sseKeepAlive)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		case _, ok := <-sub.C:
			if !ok {
				_, _ = fmt.Fprintf(w, "event: resync\nid: %d\ndata: {}\n\n", offset)
				_ = rc.Flush()
				return
			}
			if !flush() {
				return
			}
		}
	}
}

func (h *chatHandlers) memories(w http.ResponseWriter, r *http.Request) {
	m, err := h.cs.Memories(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, m)
}

func (h *chatHandlers) removeMemory(w http.ResponseWriter, r *http.Request) {
	if err := h.cs.RemoveMemory(r.Context(), r.PathValue("id"), r.PathValue("memory")); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *chatHandlers) distill(w http.ResponseWriter, r *http.Request) {
	if err := h.cs.Distill(r.Context(), r.PathValue("id")); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *chatHandlers) stats(w http.ResponseWriter, r *http.Request) {
	st, err := h.cs.Stats(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, st)
}

func (h *chatHandlers) notes(w http.ResponseWriter, r *http.Request) {
	out, err := h.cs.WorkflowNotes(r.Context(), r.URL.Query().Get("workflow"))
	if err != nil {
		h.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"notes": out})
}
