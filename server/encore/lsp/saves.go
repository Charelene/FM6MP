package lsp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"fm6mp/encore/accounts"
	"fm6mp/encore/db"
	"fm6mp/encore/saves"
	"fm6mp/encore/xtsw"
)

// The online gate and the cloud saves (the FH3MP design, see the Forza Wiki page "FH3 cloud saves: FH2MP accounts, the save store and the
// online gate").
//
// With UseAccounts every request needs the X-FH2MP-Token of a Forza Horizon 2 server account; the account, not anything the client says,
// is the caller: X-UserId is rewritten to it before a request is handled. Every request but the save API's own also needs RunHeader naming
// the account's current save run, the run of the client that restored the cloud copy before the game read its save. A game that did not
// start from the cloud copy is offline to this server, so online progress only ever comes from it.
//
// The save API (HostHeader empty, for the client's save helper, never for the game), under /<title slug>/v1/saves/:
//
//	POST   runs                          start a run: {"client"} -> {"run", "xuid", "gamertag", "containers":[{"name","revision","deleted","marker"}]}
//	GET    <container>/<revision>/<blob> one blob of a stored revision
//	PUT    <container>/<revision>?base=<revision|none>   a new revision (body: saves.DecodeRevision with the title's magic)
//	DELETE <container>?base=<revision>   the game deleted the container
//
// A revision is 16 hex digits, as Azimuth names its folders. PUT and DELETE carry RunHeader.

// SaveStore keeps the players' saves (saves.Store).
type SaveStore interface {
	BeginRun(xuid uint64, client string) (int64, []saves.Head, error)
	CurrentRun(xuid uint64) (int64, error)
	File(xuid uint64, name string, rev uint64, file string) ([]byte, error)
	Put(xuid uint64, run int64, name string, rev uint64, base uint64, hasBase bool, marker []byte, files map[string][]byte) (bool, error)
	Delete(xuid uint64, run int64, name string, base uint64) error
}

type acctKey struct{}

// accountOf is the account a request was authenticated as (nil without accounts).
func accountOf(r *http.Request) *accounts.Account {
	a, _ := r.Context().Value(acctKey{}).(*accounts.Account)
	return a
}

type runEnt struct {
	run int64
	at  time.Time
}

// runCache keeps each account's current run for a few seconds, so a request does not cost a query; a new run replaces the entry at once.
type runCache struct {
	mu sync.Mutex
	m  map[uint64]runEnt
}

const runCacheFor = 5 * time.Second

// UseAccounts turns on accounts and cloud saves on database d: tokens are checked against the Forza Horizon 2 server's tables in schema,
// saves are kept in the server's own schema.
func (s *Server) UseAccounts(d *db.DB, schema string) error {
	if d == nil {
		return errors.New("accounts and cloud saves need the database")
	}
	a, err := accounts.Open(d, schema)
	if err != nil {
		return err
	}
	s.Accounts = a
	s.Saves = saves.New(d)
	return nil
}

func (s *Server) currentRun(xuid uint64) (int64, error) {
	now := time.Now()
	s.runs.mu.Lock()
	e, ok := s.runs.m[xuid]
	s.runs.mu.Unlock()
	if ok && now.Sub(e.at) < runCacheFor {
		return e.run, nil
	}
	run, err := s.Saves.CurrentRun(xuid)
	if err != nil {
		return 0, err
	}
	s.runs.mu.Lock()
	s.runs.m[xuid] = runEnt{run, now}
	s.runs.mu.Unlock()
	return run, nil
}

// gate checks a request: the title's client check for the game's own requests, then (with accounts) the token and the save run. It answers
// a refused request itself and returns false; on success the request carries the account (accountOf) and X-UserId names it.
func (s *Server) gate(w http.ResponseWriter, r *http.Request, seq int64, host string) (*http.Request, bool) {
	if s.ClientCheck != nil && host != "" {
		if err := s.ClientCheck(r); err != nil {
			s.refuse(w, r, seq, host, http.StatusForbidden, "client_refused", err.Error(), "")
			return r, false
		}
	}
	if s.Accounts == nil {
		return r, true
	}
	a, err := s.Accounts.Authenticate(r.Header.Get(accounts.Header))
	if err != nil {
		if e, ok := accounts.IsRefusal(err); ok {
			s.refuse(w, r, seq, host, e.Status, e.Code, e.Message, "")
		} else {
			s.Log.Printf("#%d accounts: token check failed: %v", seq, err)
			s.refuse(w, r, seq, host, http.StatusServiceUnavailable, "storage", "the account service is not reachable", "")
		}
		return r, false
	}
	who := fmt.Sprintf("%#x", a.XUID)
	if !(host == "" && strings.HasPrefix(r.URL.Path, s.savesPrefix())) {
		if s.Saves == nil {
			s.refuse(w, r, seq, host, http.StatusServiceUnavailable, "storage", "the save service is not configured", who)
			return r, false
		}
		run, _ := strconv.ParseInt(strings.TrimSpace(r.Header.Get(RunHeader)), 10, 64)
		cur, err := s.currentRun(a.XUID)
		if err != nil {
			s.Log.Printf("#%d saves: run check for %s failed: %v", seq, who, err)
			s.refuse(w, r, seq, host, http.StatusServiceUnavailable, "storage", "the save service is not reachable", who)
			return r, false
		}
		if cur == 0 || run != cur {
			why := fmt.Sprintf("save run %d, the account's current run is %d", run, cur)
			if run == 0 {
				why = "no save run: the game did not start from the cloud save"
			}
			s.refuse(w, r, seq, host, http.StatusForbidden, "cloud_save_required", "online play needs the game to start from your cloud save ("+why+")", who)
			return r, false
		}
	}
	r = r.WithContext(context.WithValue(r.Context(), acctKey{}, a))
	r.Header.Set("X-UserId", strconv.FormatUint(a.XUID, 10))
	return r, true
}

// refuse answers a request that may not be served: an error frame for an LSP call (the shape the game handles), a JSON error otherwise.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, seq int64, host string, status int, code, msg, who string) {
	if who != "" {
		who = " as=" + who
	}
	s.Log.Printf("#%d REFUSED %s %s%s%s: %s (%s)", seq, r.Method, orDash(host), r.URL.Path, who, code, msg)
	if strings.HasSuffix(r.URL.Path, "/o.xtsw") {
		out := xtsw.ErrorFrame(1, "encore: "+msg)
		w.Header().Set("Content-Type", ContentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(out)))
		w.WriteHeader(http.StatusOK)
		w.Write(out)
		return
	}
	out, _ := json.Marshal(map[string]string{"error": code, "message": msg})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(status)
	w.Write(out)
}

func (s *Server) serveSaves(w http.ResponseWriter, r *http.Request, seq int64, body []byte) {
	a := accountOf(r)
	if s.Saves == nil || a == nil {
		s.refuse(w, r, seq, "", http.StatusNotFound, "saves_off", "this server keeps no saves (it runs without accounts)", "")
		return
	}
	who := fmt.Sprintf("%#x", a.XUID)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, s.savesPrefix()), "/")
	bad := func(msg string) { s.refuse(w, r, seq, "", http.StatusBadRequest, "bad_request", msg, who) }
	answer := func(status int, ctype string, out []byte, line string) {
		s.Log.Printf("#%d SAVES %s %s as=%s -> %d: %s", seq, r.Method, r.URL.RequestURI(), who, status, line)
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Length", strconv.Itoa(len(out)))
		w.WriteHeader(status)
		w.Write(out)
	}
	storeErr := func(err error) {
		var miss *saves.MissingError
		switch {
		case errors.Is(err, saves.ErrRunReplaced):
			s.refuse(w, r, seq, "", http.StatusConflict, "run_replaced", err.Error(), who)
		case errors.Is(err, saves.ErrConflict):
			s.refuse(w, r, seq, "", http.StatusConflict, "conflict", err.Error(), who)
		case errors.Is(err, saves.ErrTooMany):
			s.refuse(w, r, seq, "", http.StatusRequestEntityTooLarge, "too_many", err.Error(), who)
		case errors.As(err, &miss):
			out, _ := json.Marshal(map[string]any{"error": "missing", "message": err.Error(), "files": miss.Files})
			answer(http.StatusConflict, "application/json", out, err.Error())
		default:
			s.Log.Printf("#%d saves: %v", seq, err)
			s.refuse(w, r, seq, "", http.StatusBadRequest, "refused", err.Error(), who)
		}
	}
	runOf := func() int64 {
		v, _ := strconv.ParseInt(strings.TrimSpace(r.Header.Get(RunHeader)), 10, 64)
		return v
	}
	switch {
	case len(parts) == 1 && parts[0] == "runs" && r.Method == http.MethodPost:
		var req struct {
			Client string `json:"client"`
		}
		json.Unmarshal(body, &req)
		run, heads, err := s.Saves.BeginRun(a.XUID, req.Client)
		if err != nil {
			storeErr(err)
			return
		}
		s.runs.mu.Lock()
		s.runs.m[a.XUID] = runEnt{run, time.Now()}
		s.runs.mu.Unlock()
		ans := saves.RunAnswer{Run: run, XUID: fmt.Sprintf("0x%016x", a.XUID), GamerTag: a.GamerTag, Containers: []saves.RunContainer{}}
		live := 0
		for _, h := range heads {
			c := saves.RunContainer{Name: h.Name, Revision: saves.RevisionName(h.Revision), Deleted: h.Deleted}
			if !h.Deleted {
				c.Marker = base64.StdEncoding.EncodeToString(h.Marker)
				live++
			}
			ans.Containers = append(ans.Containers, c)
		}
		out, _ := json.Marshal(ans)
		answer(http.StatusOK, "application/json", out, fmt.Sprintf("run %d started (client %q); the cloud copy has %d containers (%d deleted)", run, req.Client, live, len(heads)-live))
	case len(parts) == 3 && r.Method == http.MethodGet:
		rev, ok := saves.ParseRevision(parts[1])
		if !ok || !saves.ValidName(parts[0]) || !saves.ValidName(parts[2]) {
			bad("container, revision or blob name is not valid")
			return
		}
		data, err := s.Saves.File(a.XUID, parts[0], rev, parts[2])
		if err != nil {
			storeErr(err)
			return
		}
		if data == nil {
			s.refuse(w, r, seq, "", http.StatusNotFound, "not_found", "no such blob in the cloud copy", who)
			return
		}
		answer(http.StatusOK, "application/octet-stream", data, fmt.Sprintf("%d bytes", len(data)))
	case len(parts) == 2 && r.Method == http.MethodPut:
		rev, ok := saves.ParseRevision(parts[1])
		if !ok || !saves.ValidName(parts[0]) {
			bad("container or revision name is not valid")
			return
		}
		base, hasBase, ok := parseBase(r.URL.Query().Get("base"))
		if !ok {
			bad("base must be a revision or none")
			return
		}
		marker, files, err := saves.DecodeRevision(s.Title.SaveMagic, body)
		if err != nil {
			bad(err.Error())
			return
		}
		stored, err := s.Saves.Put(a.XUID, runOf(), parts[0], rev, base, hasBase, marker, files)
		if err != nil {
			storeErr(err)
			return
		}
		line := fmt.Sprintf("%s revision %s stored (%d blobs sent, %d body bytes)", parts[0], parts[1], len(files), len(body))
		if !stored {
			line = fmt.Sprintf("%s revision %s is already the cloud copy's head", parts[0], parts[1])
		}
		answer(http.StatusOK, "application/json", []byte(`{"ok":true}`), line)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		base, hasBase, ok := parseBase(r.URL.Query().Get("base"))
		if !ok || !hasBase || !saves.ValidName(parts[0]) {
			bad("container name or base revision is not valid")
			return
		}
		if err := s.Saves.Delete(a.XUID, runOf(), parts[0], base); err != nil {
			storeErr(err)
			return
		}
		answer(http.StatusOK, "application/json", []byte(`{"ok":true}`), parts[0]+" deleted")
	default:
		s.refuse(w, r, seq, "", http.StatusNotFound, "not_found", "unknown save request", who)
	}
}

func parseBase(v string) (rev uint64, has, ok bool) {
	if v == "none" {
		return 0, false, true
	}
	rev, ok = saves.ParseRevision(v)
	return rev, ok, ok
}
