package saves

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"fm6mp/encore/db"
)

// Refusals of Put and Delete.
var (
	// ErrRunReplaced: the account never started a run, or the request names another run than the current one (a newer game of the same account
	// started since, or the client never restored the cloud copy).
	ErrRunReplaced = errors.New("this run is not the account's current one: another game of this account started later, or this one did not start from the cloud copy")
	// ErrConflict: the revision does not build on the server's head of the container.
	ErrConflict = errors.New("the revision does not build on the cloud copy's newest revision of this container")
	// ErrTooMany: the account holds MaxContainers containers already.
	ErrTooMany = errors.New("too many containers for one account")
)

// MissingError lists the blobs of a revision that were neither sent nor stored before under the same hash; the client sends them all again.
type MissingError struct{ Files []string }

func (e *MissingError) Error() string {
	return "blobs neither sent nor stored: " + strings.Join(e.Files, ", ")
}

// MaxContainers bounds the containers of one account (a full FH3 save has a profile plus one container per design, picture and photo).
const MaxContainers = 4096

// Head is the newest revision of one container.
type Head struct {
	Name     string
	Revision uint64
	Marker   []byte // nil for a deleted container
	Deleted  bool
	At       time.Time
}

// Store keeps the saves in the fh3 schema.
type Store struct {
	DB *db.DB
	// Keep is how many revisions of a container are kept (the head included).
	Keep int
	Now  func() time.Time
}

// New makes a store on d that keeps eight revisions per container.
func New(d *db.DB) *Store { return &Store{DB: d, Keep: 8, Now: time.Now} }

// BeginRun makes a new run the account's only writer and returns it with the heads of all its containers. Every earlier run's writes are
// refused from now on.
func (s *Store) BeginRun(xuid uint64, client string) (int64, []Head, error) {
	if len(client) > 120 {
		client = client[:120]
	}
	var run int64
	err := s.DB.Do(func(tx *db.Tx) error {
		r, err := tx.One(`INSERT INTO save_runs (xuid, run, client, started) VALUES ($1, 1, $2, $3)
			ON CONFLICT (xuid) DO UPDATE SET run = save_runs.run + 1, client = excluded.client, started = excluded.started RETURNING run`,
			int64(xuid), client, s.Now().UTC())
		if err != nil {
			return err
		}
		run = r.Int("run")
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	heads, err := s.Heads(xuid)
	return run, heads, err
}

// CurrentRun is the account's current run (0 = it never started one).
func (s *Store) CurrentRun(xuid uint64) (int64, error) {
	r, err := s.DB.One(`SELECT run FROM save_runs WHERE xuid = $1`, int64(xuid))
	if err != nil || r == nil {
		return 0, err
	}
	return r.Int("run"), nil
}

// Heads lists the newest revision of every container of the account, deleted ones included, by name.
func (s *Store) Heads(xuid uint64) ([]Head, error) {
	rows, err := s.DB.Query(`SELECT DISTINCT ON (name) name, revision, marker, deleted, at FROM save_revisions WHERE xuid = $1 ORDER BY name, revision DESC`, int64(xuid))
	if err != nil {
		return nil, err
	}
	out := make([]Head, 0, len(rows))
	for _, r := range rows {
		h := Head{Name: r.Str("name"), Revision: uint64(r.Int("revision")), Deleted: r.Bool("deleted"), At: r.Time("at")}
		if !h.Deleted {
			h.Marker = r.Bytes("marker")
		}
		out = append(out, h)
	}
	return out, nil
}

// File returns one blob of a stored revision (nil = no such blob).
func (s *Store) File(xuid uint64, name string, rev uint64, file string) ([]byte, error) {
	r, err := s.DB.One(`SELECT data FROM save_files WHERE xuid = $1 AND name = $2 AND revision = $3 AND file = $4`, int64(xuid), name, int64(rev), file)
	if err != nil || r == nil {
		return nil, err
	}
	b := r.Bytes("data")
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

type head struct {
	ok      bool
	rev     uint64
	marker  []byte
	deleted bool
}

func readHead(tx *db.Tx, xuid uint64, name string) (head, error) {
	r, err := tx.One(`SELECT revision, marker, deleted FROM save_revisions WHERE xuid = $1 AND name = $2 ORDER BY revision DESC LIMIT 1`, int64(xuid), name)
	if err != nil || r == nil {
		return head{}, err
	}
	return head{ok: true, rev: uint64(r.Int("revision")), marker: r.Bytes("marker"), deleted: r.Bool("deleted")}, nil
}

func checkRun(tx *db.Tx, xuid uint64, run int64) error {
	r, err := tx.One(`SELECT run FROM save_runs WHERE xuid = $1`, int64(xuid))
	if err != nil {
		return err
	}
	if r == nil || run <= 0 || r.Int("run") != run {
		return ErrRunReplaced
	}
	return nil
}

// Put stores a new revision of a container. base is the revision the client's copy built on (hasBase false = the client knows no live
// copy of this container on the server). files holds the blobs that are sent; a blob the marker names but files leaves out is taken from an
// earlier revision of the same container with the same SHA-256. stored is false when the server already has exactly this revision as the
// head (a repeated upload).
func (s *Store) Put(xuid uint64, run int64, name string, rev uint64, base uint64, hasBase bool, marker []byte, files map[string][]byte) (stored bool, err error) {
	if !ValidName(name) {
		return false, fmt.Errorf("container name %q is not allowed", name)
	}
	c, err := ParseCommit(marker)
	if err != nil {
		return false, err
	}
	named := map[string]Blob{}
	for _, b := range c.Blobs {
		named[b.Name] = b
	}
	for fn, data := range files {
		b, ok := named[fn]
		if !ok {
			return false, fmt.Errorf("blob %q is not in the commit marker", fn)
		}
		if int64(len(data)) != b.Size || sha256.Sum256(data) != b.SHA {
			return false, fmt.Errorf("blob %q does not match the commit marker's size and SHA-256", fn)
		}
	}
	keep := s.Keep
	if keep < 1 {
		keep = 1
	}
	err = s.DB.Do(func(tx *db.Tx) error {
		if err := checkRun(tx, xuid, run); err != nil {
			return err
		}
		h, err := readHead(tx, xuid, name)
		if err != nil {
			return err
		}
		live := h.ok && !h.deleted
		if live && h.rev == rev && bytes.Equal(h.marker, marker) {
			return nil // already the head
		}
		if hasBase != live || (live && h.rev != base) {
			return ErrConflict
		}
		if live && rev <= h.rev {
			return ErrConflict
		}
		if !h.ok {
			r, err := tx.One(`SELECT count(DISTINCT name) AS n FROM save_revisions WHERE xuid = $1`, int64(xuid))
			if err != nil {
				return err
			}
			if r.Int("n") >= MaxContainers {
				return ErrTooMany
			}
		}
		if h.ok && h.deleted {
			// A container made again after the game deleted it starts a new history (Azimuth numbers it from the beginning).
			if _, err := tx.Exec(`DELETE FROM save_revisions WHERE xuid = $1 AND name = $2`, int64(xuid), name); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO save_revisions (xuid, name, revision, marker, deleted, run, at) VALUES ($1, $2, $3, $4, false, $5, $6)`,
			int64(xuid), name, int64(rev), marker, run, s.Now().UTC()); err != nil {
			return err
		}
		var missing []string
		for _, b := range c.Blobs {
			if data, sent := files[b.Name]; sent {
				if _, err := tx.Exec(`INSERT INTO save_files (xuid, name, revision, file, sha256, data) VALUES ($1, $2, $3, $4, $5, $6)`,
					int64(xuid), name, int64(rev), b.Name, b.SHA[:], data); err != nil {
					return err
				}
				continue
			}
			n, err := tx.Exec(`INSERT INTO save_files (xuid, name, revision, file, sha256, data)
				SELECT $1, $2, $3, $4, sha256, data FROM save_files WHERE xuid = $1 AND name = $2 AND sha256 = $5 AND revision <> $3 AND octet_length(data) = $6 LIMIT 1`,
				int64(xuid), name, int64(rev), b.Name, b.SHA[:], b.Size)
			if err != nil {
				return err
			}
			if n == 0 {
				missing = append(missing, b.Name)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return &MissingError{missing}
		}
		if _, err := tx.Exec(`DELETE FROM save_revisions WHERE xuid = $1 AND name = $2 AND revision NOT IN
			(SELECT revision FROM save_revisions WHERE xuid = $1 AND name = $2 ORDER BY revision DESC LIMIT $3)`, int64(xuid), name, keep); err != nil {
			return err
		}
		stored = true
		return nil
	})
	return stored, err
}

// Delete records that the game deleted a container whose head was base. Deleting a container the server holds as deleted (or never held)
// is accepted and changes nothing.
func (s *Store) Delete(xuid uint64, run int64, name string, base uint64) error {
	if !ValidName(name) {
		return fmt.Errorf("container name %q is not allowed", name)
	}
	return s.DB.Do(func(tx *db.Tx) error {
		if err := checkRun(tx, xuid, run); err != nil {
			return err
		}
		h, err := readHead(tx, xuid, name)
		if err != nil {
			return err
		}
		if !h.ok || h.deleted {
			return nil
		}
		if h.rev != base {
			return ErrConflict
		}
		_, err = tx.Exec(`INSERT INTO save_revisions (xuid, name, revision, marker, deleted, run, at) VALUES ($1, $2, $3, ''::bytea, true, $4, $5)`,
			int64(xuid), name, int64(h.rev+1), run, s.Now().UTC())
		return err
	})
}
