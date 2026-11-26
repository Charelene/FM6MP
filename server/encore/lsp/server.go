// Package lsp is the title-neutral core of an Encore "LSP" server: the stand-in for Turn 10's Xls web services (the bin/xtsw calls a Forza
// game sends to gameservices.<title>.forzamotorsport.net/.../o.xtsw), with the online gate of the Encore titles (FH2MP accounts, cloud
// saves, the title's client check) and the cloud-save API. A title adapter (for example fm6mp/fm6) gives it the title's schemas and
// handlers; nothing here knows a game.
//
// The structure is carried over from the FH3MP server's internal/lsp, cut down to what every title shares.
//
// The client side (a shim inside the game's process) forwards every HTTP request the game makes to this server and names the host the
// game meant in HostHeader. The server listens on loopback only; a public deployment puts it behind a TLS proxy or tunnel.
package lsp

import (
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fm6mp/encore/accounts"
	"fm6mp/encore/xtsw"
)

// Headers the client side sets on forwarded requests.
const (
	// HostHeader is the host the game meant to talk to ("" = a request of the client side itself, e.g. the save helper).
	HostHeader = "X-Encore-Host"
	// RunHeader names the client's save run (see saves.go).
	RunHeader = "X-Encore-Save-Run"
)

// ContentType of an LSP body.
const ContentType = "bin/xtsw"

// Title names the game a server stands in for.
type Title struct {
	Name      string // "Forza Motorsport 6"
	Slug      string // path element of the client-side API, e.g. "fm6mp" for /fm6mp/v1/saves/
	TitleID   uint32 // the Xbox title id (X-TitleID of every LSP call, decimal)
	SaveMagic string // first line of a save-revision upload body, e.g. "FM6S1\n"
}

// Ctx is what a handler sees of one LSP call.
type Ctx struct {
	Srv         *Server
	Seq         int64
	Class       string // base class, e.g. "Forza.WebServices.User"
	Method      string
	Call        *Call // nil when the catalogue does not know the call
	UserID      uint64
	Correlation string
	// Transaction is the id the game gave a transacted call ("" for other calls).
	Transaction string
	// Account is the signed-in account (nil when the server runs without accounts).
	Account *accounts.Account
	// Header is the request's header (after the gate rewrote the identity headers).
	Header http.Header
	Req    *xtsw.Struct // decoded request, nil when the call has no parameters or decoding failed
	Now    time.Time
}

// Logf logs a line tagged with the request number.
func (c *Ctx) Logf(format string, a ...any) {
	if c.Srv != nil && c.Srv.Log != nil {
		c.Srv.Log.Printf("#%d %s", c.Seq, fmt.Sprintf(format, a...))
	}
}

// Handler answers one call. It returns the <Call>_Results struct (all root fields present), or nil for the all-default result. An
// *xtsw.Error becomes an error frame; any other error is logged and also becomes an error frame.
type Handler func(*Ctx) (*xtsw.Struct, error)

// RestHandler answers a non-LSP request for a host (an Xbox Live REST service the game calls). ok false = not served (404).
type RestHandler func(r *http.Request, body []byte) (status int, ctype string, out []byte, ok bool)

// AccountChecker authenticates a client's account token (accounts.Service).
type AccountChecker interface {
	Authenticate(token string) (*accounts.Account, error)
}

// Server is the HTTP handler.
type Server struct {
	Title Title
	Cat   *Catalogue
	Log   *Logger
	Now   func() time.Time
	// Accounts checks the FH2MP account token of every request and Saves keeps the players' saves (both nil = development mode: no gate, no
	// save API; set them with UseAccounts).
	Accounts AccountChecker
	Saves    SaveStore
	// Tx keeps the answers of transacted calls (never nil after New).
	Tx TxStore
	// ClientCheck is the title's check of the game client (nil = none). It sees every request before it is served; an error refuses the
	// request with the error's text as the reason. Requests of the client side itself (HostHeader empty) are not checked.
	ClientCheck func(r *http.Request) error
	// AllowRemote serves peers that are not on loopback (for a deployment behind a proxy on another host). Off by default.
	AllowRemote bool
	handlers    map[[2]string]Handler
	failing     map[[2]string]string
	rest        map[string]RestHandler
	seq         atomic.Int64
	runs        runCache
	tagMu       sync.Mutex
	tags        map[uint64]string
}

// New makes a server for a title with the core's built-in calls registered.
func New(t Title, cat *Catalogue, log *Logger) *Server {
	if cat == nil {
		cat = NewCatalogue()
	}
	s := &Server{Title: t, Cat: cat, Log: log, Now: time.Now, Tx: NewMemoryTx(), handlers: map[[2]string]Handler{}, failing: map[[2]string]string{},
		rest: map[string]RestHandler{}, runs: runCache{m: map[uint64]runEnt{}}, tags: map[uint64]string{}}
	registerCore(s)
	return s
}

// Register installs a handler for a class (with or without assembly) and method. A handler wins over a Fail entry of the same call.
func (s *Server) Register(class, method string, h Handler) {
	s.handlers[[2]string{BaseClass(class), method}] = h
}

// Fail makes a call answer with an error frame instead of an all-default result: for reads whose empty success would replace data the game
// ships with, and for features the server keeps switched off.
func (s *Server) Fail(class, method, why string) {
	s.failing[[2]string{BaseClass(class), method}] = why
}

// Failing reports why a call is refused on purpose ("" = it is not).
func (s *Server) Failing(class, method string) string {
	return s.failing[[2]string{BaseClass(class), method}]
}

// HandleHost serves the non-LSP requests for a host (lower case, no port).
func (s *Server) HandleHost(host string, h RestHandler) { s.rest[strings.ToLower(host)] = h }

// NoteGamerTag remembers the name an account logged on with.
func (s *Server) NoteGamerTag(xuid uint64, tag string) {
	s.tagMu.Lock()
	defer s.tagMu.Unlock()
	s.tags[xuid] = tag
}

// GamerTag is the name an account last logged on with ("" = not seen by this process).
func (s *Server) GamerTag(xuid uint64) string {
	s.tagMu.Lock()
	defer s.tagMu.Unlock()
	return s.tags[xuid]
}

func normHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return h
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) savesPrefix() string { return "/" + s.Title.Slug + "/v1/saves/" }

// ServeHTTP gates and routes a request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	seq := s.seq.Add(1)
	if !s.AllowRemote && !isLoopbackAddr(r.RemoteAddr) {
		s.Log.Printf("#%d REFUSED non-loopback peer %s", seq, r.RemoteAddr)
		http.Error(w, "loopback only", http.StatusForbidden)
		return
	}
	host := normHost(r.Header.Get(HostHeader))
	path := r.URL.Path
	if host == "" && (path == "/" || path == "/healthz") {
		s.plain(w, seq, r, host, nil, http.StatusOK, "text/plain", []byte("encore-lsp "+s.Title.Slug+"\n"))
		return
	}
	var allowed bool
	if r, allowed = s.gate(w, r, seq, host); !allowed {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		s.Log.Printf("#%d read body failed: %v", seq, err)
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	switch {
	case strings.HasSuffix(path, "/o.xtsw") && (host == "" || strings.HasSuffix(host, ".forzamotorsport.net")):
		if r.Method != http.MethodPost {
			s.plain(w, seq, r, host, body, http.StatusMethodNotAllowed, "text/plain", []byte("POST only"))
			return
		}
		s.serveXtsw(w, r, seq, host, body)
	case host == "" && strings.HasPrefix(path, s.savesPrefix()):
		s.serveSaves(w, r, seq, body)
	default:
		if h := s.rest[host]; h != nil {
			if st, ctype, out, ok := h(r, body); ok {
				s.plain(w, seq, r, host, body, st, ctype, out)
				return
			}
		}
		// Anything else (other Xbox Live services, other Turn 10 hosts): a plain 404, which the game's callers take as "service unavailable".
		s.plain(w, seq, r, host, body, http.StatusNotFound, "application/json", []byte(`{"code":0,"description":"encore: not served"}`))
	}
}

func (s *Server) plain(w http.ResponseWriter, seq int64, r *http.Request, host string, body []byte, status int, ctype string, out []byte) {
	lines := []string{fmt.Sprintf("#%d %s %s%s (non-LSP) body=%d -> %d %s %d bytes", seq, r.Method, orDash(host), r.URL.RequestURI(), len(body), status, ctype, len(out))}
	if len(body) > 0 {
		lines = append(lines, "body: "+hexLine(body, 128))
	}
	s.Log.Block(lines...)
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(status)
	w.Write(out)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func hexLine(b []byte, max int) string {
	if len(b) <= max {
		return hex.EncodeToString(b)
	}
	return hex.EncodeToString(b[:max]) + fmt.Sprintf("... (%d bytes)", len(b))
}

// ParseUserID reads X-UserId: the game prints "0x%llx"; the gate writes decimal.
func ParseUserID(s string) uint64 {
	s = strings.TrimSpace(s)
	base := 10
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s, base = s[2:], 16
	}
	v, _ := strconv.ParseUint(s, base, 64)
	return v
}

func (s *Server) serveXtsw(w http.ResponseWriter, r *http.Request, seq int64, host string, body []byte) {
	h := r.Header
	ctx := &Ctx{Srv: s, Seq: seq, Class: BaseClass(h.Get("X-ClassName")), Method: h.Get("X-Method"), UserID: ParseUserID(h.Get("X-UserId")),
		Correlation: h.Get("X-CorrelationId"), Transaction: strings.ToLower(strings.TrimSpace(h.Get("X-TransactionId"))), Header: h, Now: s.Now().UTC()}
	ctx.Account = accountOf(r)
	ctx.Call = s.Cat.Lookup(ctx.Class, ctx.Method)
	name := CallName(ctx.Class, ctx.Method)
	lines := []string{fmt.Sprintf("#%d %s %s%s %s [%s | %s] user=%#x title=%s corr=%s body=%d", seq, r.Method, orDash(host), r.URL.RequestURI(), name, ctx.Class, ctx.Method,
		ctx.UserID, orDash(h.Get("X-TitleID")), orDash(ctx.Correlation), len(body))}
	if ctx.Transaction != "" {
		lines = append(lines, "transaction id: "+ctx.Transaction)
	}
	var out []byte
	var status string
	switch {
	case ctx.Method == "":
		out, status = xtsw.ErrorFrame(1, "encore: no X-Method header"), "error (no X-Method)"
	default:
		replayed := false
		if ctx.Transaction != "" && ctx.UserID != 0 {
			if prev, _, err := s.Tx.Get(ctx.UserID, ctx.Transaction); err != nil {
				lines = append(lines, "transaction lookup failed: "+err.Error())
			} else if prev != nil {
				out, status, replayed = prev, "replayed the answer this transaction got before", true
			}
		}
		if !replayed {
			lines = append(lines, s.decodeRequest(ctx, body)...)
			out, status = s.answer(ctx, &lines)
			if ctx.Transaction != "" && ctx.UserID != 0 {
				if err := s.Tx.Put(ctx.UserID, ctx.Transaction, name, out, ctx.Now); err != nil {
					lines = append(lines, "transaction answer not kept: "+err.Error())
				}
			}
		}
	}
	lines = append(lines, fmt.Sprintf("-> HTTP 200 %s, frame %d bytes: %s", ContentType, len(out), status))
	s.Log.Block(lines...)
	w.Header().Set("Content-Type", ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(http.StatusOK)
	w.Write(out)
}

func (s *Server) decodeRequest(ctx *Ctx, body []byte) []string {
	if ctx.Call == nil {
		if len(body) == 0 {
			return nil
		}
		return []string{"args (call not in the catalogue, raw): " + hexLine(body, 256)}
	}
	if len(ctx.Call.Params) == 0 {
		if len(body) > 0 {
			return []string{fmt.Sprintf("args: schema has no parameters but body has %d bytes: %s", len(body), hexLine(body, 128))}
		}
		return nil
	}
	req, rest, err := xtsw.Decode(ctx.Call.Params, body)
	if err != nil {
		return []string{"args: DECODE FAILED: " + err.Error(), "raw: " + hexLine(body, 256)}
	}
	ctx.Req = req
	lines := []string{"args:"}
	for i, row := range xtsw.Flatten(ctx.Call.Params, req) {
		if i >= 60 {
			lines = append(lines, "  ...")
			break
		}
		lines = append(lines, fmt.Sprintf("  %s = %s  <%s>", row.Path, row.Value, row.Type))
	}
	if rest > 0 {
		lines = append(lines, fmt.Sprintf("  WARNING: %d unread byte(s) after the schema", rest))
	}
	return lines
}

// Answer runs the call's handler (or the all-default answer) and returns the response frame; exported for tests and tools.
func (s *Server) answer(ctx *Ctx, lines *[]string) (out []byte, status string) {
	key := [2]string{ctx.Class, ctx.Method}
	h := s.handlers[key]
	if why, bad := s.failing[key]; bad && h == nil {
		*lines = append(*lines, "refused on purpose: "+why)
		return xtsw.ErrorFrame(1, "encore: "+why), "error result (refused: " + why + ")"
	}
	if h == nil && ctx.Call == nil {
		return xtsw.ErrorFrame(1, "encore: unknown call "+ctx.Class+"."+ctx.Method), "error result (unknown call)"
	}
	var res *xtsw.Struct
	if h != nil {
		var err error
		res, err = s.run(h, ctx)
		if err != nil {
			if xe, ok := err.(*xtsw.Error); ok {
				return xtsw.ErrorFrame(xe.Code, xe.Text), "error result: " + xe.Text
			}
			*lines = append(*lines, "handler failed: "+err.Error())
			return xtsw.ErrorFrame(1, "encore: "+err.Error()), "error result (handler failed)"
		}
	}
	if ctx.Call == nil {
		return xtsw.Frame(xtsw.ResultOK, 0, "", nil), "ok (empty body)"
	}
	status = "ok"
	if res == nil {
		res = xtsw.DefaultStruct(ctx.Call.Results)
		if h == nil {
			status = "ok (no handler: all-default " + ctx.Call.Name() + " results)"
		}
	}
	payload, err := xtsw.Encode(ctx.Call.Results, res)
	if err != nil {
		*lines = append(*lines, "encode failed: "+err.Error())
		return xtsw.ErrorFrame(1, "encore: "+err.Error()), "error result (encode failed)"
	}
	return xtsw.Frame(xtsw.ResultOK, 0, "", payload), status
}

func (s *Server) run(h Handler, ctx *Ctx) (res *xtsw.Struct, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return h(ctx)
}

// ListenLoopback listens on addr, which must be a loopback IP address (or "localhost") with a port; anything else is refused.
func ListenLoopback(addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("bad listen address %q: %w", addr, err)
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("refusing to listen on %q: only loopback addresses (127.0.0.0/8, ::1) are allowed", addr)
	}
	return net.Listen("tcp", net.JoinHostPort(ip.String(), port))
}
