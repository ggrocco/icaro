package api

import (
	"net/http"
	"strings"

	"icaro/internal/service"
	"icaro/internal/service/botsvc"
)

// RegisterBots mounts the bot management endpoints (ADR 0051). Only
// people manage bots: these routes take an API token or the UI's session,
// never an agent's identity. Reading needs read scope; every change needs
// write.
func RegisterBots(s *Server, b *botsvc.Service) {
	h := &botHandlers{s: s, b: b}
	m := s.Mux()
	m.Handle("GET /api/v1/bots", s.Auth(service.ScopeRead, h.list))
	m.Handle("POST /api/v1/bots", s.Auth(service.ScopeWrite, h.create))
	m.Handle("GET /api/v1/bots/{name}", s.Auth(service.ScopeRead, h.get))
	m.Handle("PATCH /api/v1/bots/{name}", s.Auth(service.ScopeWrite, h.update))
	m.Handle("DELETE /api/v1/bots/{name}", s.Auth(service.ScopeWrite, h.remove))
	m.Handle("POST /api/v1/bots/{name}/{action}", s.Auth(service.ScopeWrite, h.move))
	m.Handle("POST /api/v1/bots/{name}/reset-login", s.Auth(service.ScopeWrite, h.resetLogin))
	// A bot's computer (ADR 0053): its state, a stop, and a reset that
	// wipes its browser profile.
	m.Handle("GET /api/v1/bots/{name}/computer", s.Auth(service.ScopeRead, h.computer))
	m.Handle("POST /api/v1/bots/{name}/computer/stop", s.Auth(service.ScopeWrite, h.stopComputer))
	m.Handle("POST /api/v1/bots/{name}/computer/reset", s.Auth(service.ScopeWrite, h.resetComputer))
	m.Handle("GET /api/v1/bots/{name}/computer/tabs", s.Auth(service.ScopeRead, h.tabs))
	m.Handle("GET /api/v1/bots/{name}/computer/log", s.Auth(service.ScopeRead, h.browserLog))
	// The inbox (ADR 0052): a person's messages, the bot's threads and
	// the deliveries it acts on.
	m.Handle("POST /api/v1/bots/{name}/messages", s.Auth(service.ScopeWrite, h.send))
	m.Handle("GET /api/v1/bots/{name}/threads", s.Auth(service.ScopeRead, h.threads))
	m.Handle("GET /api/v1/bots/{name}/threads/{thread}", s.Auth(service.ScopeRead, h.thread))
	m.Handle("POST /api/v1/bots/{name}/threads/{thread}/close", s.Auth(service.ScopeWrite, h.closeThread))
	m.Handle("GET /api/v1/bots/{name}/deliveries", s.Auth(service.ScopeRead, h.deliveries))
	m.Handle("GET /api/v1/bots/{name}/deliveries/{delivery}", s.Auth(service.ScopeRead, h.delivery))
	m.Handle("POST /api/v1/bots/{name}/deliveries/{delivery}/cancel", s.Auth(service.ScopeWrite, h.cancel))
	m.Handle("POST /api/v1/bots/{name}/deliveries/{delivery}/retry", s.Auth(service.ScopeWrite, h.retry))
	// Every bot's deliveries at once, for what a person watches. It is
	// not under /bots/, where any name is a bot's.
	m.Handle("GET /api/v1/bot-deliveries", s.Auth(service.ScopeRead, h.allDeliveries))
}

type botHandlers struct {
	s *Server
	b *botsvc.Service
}

func (h *botHandlers) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.List(r.Context(), r.URL.Query().Get("all") == "true")
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	if out == nil {
		out = []botsvc.Bot{}
	}
	// The profiles bots may run under come along, for a form that creates
	// one; with none, bots are off. So do the computer profiles a bot may
	// name.
	writeJSON(w, http.StatusOK, map[string]any{"bots": out, "profiles": h.b.Profiles(), "computer_profiles": h.b.ComputerProfiles()})
}

func (h *botHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in botsvc.CreateRequest
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	b, err := h.b.Create(r.Context(), actor(r), in)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (h *botHandlers) get(w http.ResponseWriter, r *http.Request) {
	b, err := h.b.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *botHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in botsvc.UpdateRequest
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	b, err := h.b.Update(r.Context(), r.PathValue("name"), in)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *botHandlers) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.b.Remove(r.Context(), r.PathValue("name")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *botHandlers) move(w http.ResponseWriter, r *http.Request) {
	b, err := h.b.Move(r.Context(), r.PathValue("name"), r.PathValue("action"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (h *botHandlers) resetLogin(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.ResetLogin(r.Context(), r.PathValue("name"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *botHandlers) send(w http.ResponseWriter, r *http.Request) {
	var in botsvc.SendRequest
	if err := readJSON(r, &in); err != nil {
		h.s.writeError(w, err)
		return
	}
	out, err := h.b.Send(r.Context(), r.PathValue("name"), actor(r), in)
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h *botHandlers) threads(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Threads(r.Context(), r.PathValue("name"), r.URL.Query().Get("all") == "true")
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	if out == nil {
		out = []botsvc.Thread{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": out})
}

func (h *botHandlers) thread(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Thread(r.Context(), r.PathValue("name"), r.PathValue("thread"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *botHandlers) closeThread(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.CloseThread(r.Context(), r.PathValue("name"), r.PathValue("thread"), actor(r))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// deliveries lists a bot's deliveries: ?status= (repeated or
// comma-separated), ?thread= and ?limit=.
func (h *botHandlers) deliveries(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Deliveries(r.Context(), r.PathValue("name"), deliveryFilter(r))
	h.writeDeliveries(w, out, err)
}

// allDeliveries lists every bot's deliveries, each with its bot's name:
// ?status=, ?origin= (person, bot or workflow; repeated or
// comma-separated) and ?limit=.
func (h *botHandlers) allDeliveries(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.AllDeliveries(r.Context(), deliveryFilter(r))
	h.writeDeliveries(w, out, err)
}

func (h *botHandlers) writeDeliveries(w http.ResponseWriter, out []botsvc.Delivery, err error) {
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	if out == nil {
		out = []botsvc.Delivery{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": out})
}

// deliveryFilter reads ?thread=, ?limit=, and the lists ?status= and
// ?origin=.
func deliveryFilter(r *http.Request) botsvc.DeliveryFilter {
	q := r.URL.Query()
	return botsvc.DeliveryFilter{Thread: q.Get("thread"), Limit: queryInt(r, "limit", 0), Statuses: queryList(q["status"]), Origins: queryList(q["origin"])}
}

// queryList splits repeated, comma-separated query values.
func queryList(vs []string) []string {
	var out []string
	for _, v := range vs {
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (h *botHandlers) delivery(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Delivery(r.Context(), r.PathValue("name"), r.PathValue("delivery"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *botHandlers) cancel(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Cancel(r.Context(), r.PathValue("name"), r.PathValue("delivery"), actor(r))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *botHandlers) retry(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Retry(r.Context(), r.PathValue("name"), r.PathValue("delivery"), actor(r))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h *botHandlers) computer(w http.ResponseWriter, r *http.Request) {
	c, err := h.b.Computer(r.Context(), r.PathValue("name"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *botHandlers) stopComputer(w http.ResponseWriter, r *http.Request) {
	if err := h.b.StopComputer(r.Context(), r.PathValue("name")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// tabs lists every thread's tabs on a bot's computer.
func (h *botHandlers) tabs(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.Tabs(r.Context(), r.PathValue("name"))
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	if out == nil {
		out = []botsvc.Tab{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tabs": out})
}

// browserLog returns the last lines of a bot's browser log, oldest
// first: ?limit= and ?thread=.
func (h *botHandlers) browserLog(w http.ResponseWriter, r *http.Request) {
	out, err := h.b.BrowserLog(r.Context(), r.PathValue("name"), botsvc.LogQuery{Limit: queryInt(r, "limit", 0), Thread: r.URL.Query().Get("thread")})
	if err != nil {
		h.s.writeError(w, err)
		return
	}
	if out == nil {
		out = []botsvc.LogLine{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": out})
}

func (h *botHandlers) resetComputer(w http.ResponseWriter, r *http.Request) {
	if err := h.b.ResetComputer(r.Context(), r.PathValue("name")); err != nil {
		h.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
