// Package accounts checks the session tokens of Forza Horizon 2 server accounts (carried over from the FH3MP server). The Encore titles have
// no accounts of their own: one FH2MP account is the player in every game. A player signs in at
// the Forza Horizon 2 server's /v1/auth/login with the Ed25519 key of their FH2MP account and sends the token it hands out as
// X-FH2MP-Token. This package reads that server's tables (accounts, auth_sessions in its schema of the shared database) the way its
// auth.Authenticate does: the token's SHA-256 names a live session, the account's xuid and gamertag are the caller's identity, a ban or an
// expired session refuses it, and a session in use is kept alive (last_used, expires) at most every five minutes.
//
// The token is never stored here and never logged. Registration, sign-in, bans and sign-out stay with the Forza Horizon 2 server.
package accounts

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"fm6mp/encore/db"
)

// The Forza Horizon 2 server's session rules (its auth package): a session ends after 12 h without use or 72 h after sign-in; this
// package writes last_used at most every TouchEvery and rereads a session at most every CacheFor.
const (
	SessionIdle = 12 * time.Hour
	TouchEvery  = 5 * time.Minute
	CacheFor    = 20 * time.Second
	// Header carries the token on every request of a signed-in client.
	Header = "X-FH2MP-Token"
)

// Account is the identity a token stands for.
type Account struct {
	XUID     uint64
	GamerTag string
}

// Error is a refusal: Status is the HTTP status the caller should answer, Code a short machine word, Message what a player may be told.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func refuse(status int, code, msg string) *Error { return &Error{status, code, msg} }

// IsRefusal tells a refused token from a storage failure.
func IsRefusal(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

type entry struct {
	acct    Account
	expires float64
	hard    float64
	banned  bool
	until   float64 // 0 = permanent
	reason  string
	written float64
	checked time.Time
}

// Service authenticates tokens against the Forza Horizon 2 server's tables in Schema.
type Service struct {
	DB     *db.DB
	Schema string
	Now    func() time.Time
	mu     sync.Mutex
	cache  map[[32]byte]*entry
}

var schemaRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// Open checks that the account tables are there and readable, and returns the service.
func Open(d *db.DB, schema string) (*Service, error) {
	if schema == "" {
		schema = "public"
	}
	if !schemaRe.MatchString(schema) {
		return nil, fmt.Errorf("accounts: %q is not a schema name", schema)
	}
	s := &Service{DB: d, Schema: schema, Now: time.Now, cache: map[[32]byte]*entry{}}
	if _, err := d.Query("SELECT s.token_hash, s.xuid, s.expires, s.hard_expires, s.last_used, s.revoked, a.gamertag, a.banned_at, a.ban_until, a.ban_reason " +
		"FROM " + schema + ".auth_sessions s JOIN " + schema + ".accounts a ON a.xuid = s.xuid LIMIT 0"); err != nil {
		return nil, fmt.Errorf("accounts: the Forza Horizon 2 server's account tables in schema %s cannot be read: %w", schema, err)
	}
	return s, nil
}

func unix(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// Authenticate returns the account of a live session token. A refusal is an *Error; any other error is a storage failure.
func (s *Service) Authenticate(token string) (*Account, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, refuse(401, "no_token", "not signed in")
	}
	if !strings.HasPrefix(token, "fh2.") || len(token) > 80 {
		return nil, refuse(401, "invalid_token", "not a session token")
	}
	h := sha256.Sum256([]byte(token))
	now := s.Now()
	s.mu.Lock()
	e := s.cache[h]
	s.mu.Unlock()
	if e == nil || now.Sub(e.checked) > CacheFor {
		r, err := s.DB.One("SELECT s.xuid, s.expires, s.hard_expires, s.last_used, a.gamertag, a.banned_at, a.ban_until, a.ban_reason "+
			"FROM "+s.Schema+".auth_sessions s JOIN "+s.Schema+".accounts a ON a.xuid = s.xuid WHERE s.token_hash = $1 AND s.revoked = 0", h[:])
		if err != nil {
			return nil, err
		}
		if r == nil {
			s.mu.Lock()
			delete(s.cache, h)
			s.mu.Unlock()
			return nil, refuse(401, "invalid_token", "no live session for this token: sign in again")
		}
		e = &entry{acct: Account{XUID: uint64(r.Int("xuid")), GamerTag: r.Str("gamertag")}, expires: r.Float("expires"), hard: r.Float("hard_expires"),
			written: r.Float("last_used"), reason: r.Str("ban_reason"), checked: now}
		if !r.IsNull("banned_at") && r.Float("banned_at") != 0 {
			e.banned = true
			if !r.IsNull("ban_until") {
				e.until = r.Float("ban_until")
			}
		}
		s.mu.Lock()
		s.cache[h] = e
		s.mu.Unlock()
	}
	s.mu.Lock()
	snap := *e
	s.mu.Unlock()
	t := unix(now)
	if snap.banned && (snap.until == 0 || t < snap.until) {
		when := "permanently"
		if snap.until != 0 {
			when = "until " + time.Unix(int64(snap.until), 0).UTC().Format("2006-01-02 15:04") + " UTC"
		}
		msg := "This account is banned " + when + "."
		if snap.reason != "" {
			msg += " Reason: " + snap.reason
		}
		return nil, refuse(403, "banned", msg)
	}
	if t > snap.expires || t > snap.hard {
		return nil, refuse(401, "token_expired", "the session expired: sign in again")
	}
	if t-snap.written > TouchEvery.Seconds() {
		exp := math.Min(t+SessionIdle.Seconds(), snap.hard)
		s.mu.Lock()
		e.written, e.expires = t, exp
		s.mu.Unlock()
		if err := s.DB.Do(func(tx *db.Tx) error {
			_, err := tx.Exec("UPDATE "+s.Schema+".auth_sessions SET last_used = $1, expires = $2 WHERE token_hash = $3", t, exp, h[:])
			return err
		}); err != nil {
			return nil, err
		}
	}
	a := snap.acct
	return &a, nil
}
