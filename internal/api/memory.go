package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"icaro/internal/mcp"
	"icaro/internal/service"
	"icaro/internal/service/memorysvc"
)

// Headers the host MCP endpoint reads to scope a connection. They are
// trusted because /mcp is authenticated like the API: the caller is the
// local user (or a token holder), who may read every project anyway.
const (
	HeaderProject = "X-Icaro-Project"
	HeaderBranch  = "X-Icaro-Branch"
	HeaderAgent   = "X-Icaro-Agent"
)

// RegisterMemory mounts the memory REST fallback under /api/v1/memory and
// the host MCP endpoint at /mcp (architecture §8, §10).
func RegisterMemory(s *Server, ms *memorysvc.Service, host *mcp.Server) {
	m := s.Mux()
	h := &memoryHandlers{s: s, ms: ms}
	m.Handle("POST /api/v1/memory", s.Auth(service.ScopeWrite, h.write))
	m.Handle("GET /api/v1/memory", s.Auth(service.ScopeRead, h.query))
	m.Handle("GET /api/v1/memory/handoffs", s.Auth(service.ScopeRead, h.handoffs))
	m.Handle("POST /api/v1/memory/ingest", s.Auth(service.ScopeWrite, h.ingest))
	m.Handle("POST /api/v1/memory/import", s.Auth(service.ScopeWrite, h.importExport))
	m.Handle("GET /api/v1/memory/{id}", s.Auth(service.ScopeRead, h.provenance))
	m.Handle("POST /api/v1/memory/{id}/accept", s.Auth(service.ScopeWrite, h.accept))
	if host != nil {
		mh := host.HTTPHandler(func(r *http.Request) (mcp.Caller, error) {
			tok := TokenFrom(r.Context())
			c := mcp.Caller{Principal: tok.Name, Scope: tok.Scope, Branch: r.Header.Get(HeaderBranch), Agent: r.Header.Get(HeaderAgent)}
			if p := r.Header.Get(HeaderProject); p != "" {
				if !memorysvc.ValidProjectID(p) {
					return mcp.Caller{}, fmt.Errorf("invalid %s header", HeaderProject)
				}
				c.ProjectID = p
			}
			return c, nil
		})
		for _, method := range []string{"POST", "GET", "DELETE"} {
			m.Handle(method+" /mcp", s.Auth(service.ScopeRead, mh.ServeHTTP))
		}
	}
}

type memoryHandlers struct {
	s  *Server
	ms *memorysvc.Service
}

// reply writes v with status, or the error.
func (h *memoryHandlers) reply(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		h.s.WriteError(w, err)
		return
	}
	WriteJSON(w, status, v)
}

func (h *memoryHandlers) write(w http.ResponseWriter, r *http.Request) {
	var in memorysvc.WriteRequest
	if err := ReadJSON(r, &in); err != nil {
		h.s.WriteError(w, err)
		return
	}
	m, err := h.ms.Write(r.Context(), in)
	h.reply(w, http.StatusCreated, m, err)
}

func (h *memoryHandlers) query(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := h.ms.Query(r.Context(), q.Get("project"), memorysvc.QueryParams{
		Text: q.Get("q"), Branch: q.Get("branch"), Agent: q.Get("agent"), Source: q.Get("source"),
		Status: q.Get("status"), Kinds: q.Get("kind"), Since: q.Get("since"), Limit: queryInt(r, "limit", 10),
		IncludeSuperseded: q.Get("include_superseded"),
	})
	h.reply(w, http.StatusOK, res, err)
}

func (h *memoryHandlers) handoffs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := h.ms.Handoffs(r.Context(), q.Get("project"), q.Get("branch"))
	h.reply(w, http.StatusOK, res, err)
}

func (h *memoryHandlers) provenance(w http.ResponseWriter, r *http.Request) {
	p, err := h.ms.Provenance(r.Context(), r.URL.Query().Get("project"), r.PathValue("id"))
	h.reply(w, http.StatusOK, p, err)
}

func (h *memoryHandlers) accept(w http.ResponseWriter, r *http.Request) {
	var in memorysvc.AcceptRequest
	if err := ReadJSON(r, &in); err != nil {
		h.s.WriteError(w, err)
		return
	}
	m, err := h.ms.Accept(r.Context(), r.PathValue("id"), in)
	h.reply(w, http.StatusOK, m, err)
}

func (h *memoryHandlers) ingest(w http.ResponseWriter, r *http.Request) {
	var in memorysvc.IngestRequest
	if err := ReadJSON(r, &in); err != nil {
		h.s.WriteError(w, err)
		return
	}
	res, err := h.ms.Ingest(r.Context(), in)
	h.reply(w, http.StatusOK, res, err)
}

func (h *memoryHandlers) importExport(w http.ResponseWriter, r *http.Request) {
	var in memorysvc.ImportRequest
	// Exports can be larger than the default 1 MiB JSON cap.
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.s.WriteError(w, &service.BadRequest{Msg: "import body exceeds 32 MiB"})
		return
	}
	if err := decodeMemoryJSON(body, &in); err != nil {
		h.s.WriteError(w, err)
		return
	}
	rep, err := h.ms.Import(r.Context(), in)
	h.reply(w, http.StatusOK, rep, err)
}

func decodeMemoryJSON(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &service.BadRequest{Msg: "invalid JSON body: " + err.Error()}
	}
	return nil
}
