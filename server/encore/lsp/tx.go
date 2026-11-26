package lsp

import (
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"fm6mp/encore/db"
	"fm6mp/encore/xtsw"
)

// Transacted calls. The Xls client writes a transacted call to its per-user transaction log before it sends it with X-TransactionId, and
// asks again for the answer of every entry that is still open after the next logon: Xls::TransactionLogEntry::Reconcile (FM6 RVA 0x61f7f0)
// sends Xls.WebServices.Transaction.Reconcile{transactionId guid, cbBufferSize i32} and expects {WebRequestPayload blob, cbMaxAvailable
// i32} (FM6 descriptors 0x1038df0 / 0x1038f10) [C]. The ReconciliationMessage hands the payload to Xls::ProcessWebMessageResponse
// (0x617790), the same routine that reads a live answer, so the payload is the original response frame [I]. The server therefore keeps
// the frame of every transacted call and answers a repeated id with the same frame, never running the call twice.

// TxStore keeps the answer frames of transacted calls by account and transaction id.
type TxStore interface {
	Get(xuid uint64, id string) (frame []byte, call string, err error) // frame nil = unknown id
	Put(xuid uint64, id, call string, frame []byte, at time.Time) error
}

// MemoryTx is a TxStore in memory (development mode without a database).
type MemoryTx struct {
	mu sync.Mutex
	m  map[string]memTx
}

type memTx struct {
	call  string
	frame []byte
}

// NewMemoryTx makes an empty in-memory store.
func NewMemoryTx() *MemoryTx { return &MemoryTx{m: map[string]memTx{}} }

func txKey(xuid uint64, id string) string { return fmt.Sprintf("%x/%s", xuid, id) }

// Get implements TxStore.
func (t *MemoryTx) Get(xuid uint64, id string) ([]byte, string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.m[txKey(xuid, id)]
	if !ok {
		return nil, "", nil
	}
	return append([]byte(nil), e.frame...), e.call, nil
}

// Put implements TxStore (the first answer of an id stays).
func (t *MemoryTx) Put(xuid uint64, id, call string, frame []byte, _ time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.m[txKey(xuid, id)]; !ok {
		t.m[txKey(xuid, id)] = memTx{call, append([]byte(nil), frame...)}
	}
	return nil
}

// DBTx is a TxStore in the server's schema (table lsp_transactions).
type DBTx struct{ DB *db.DB }

// Get implements TxStore.
func (t DBTx) Get(xuid uint64, id string) ([]byte, string, error) {
	r, err := t.DB.One(`SELECT call, frame FROM lsp_transactions WHERE xuid = $1 AND id = $2`, int64(xuid), id)
	if err != nil || r == nil {
		return nil, "", err
	}
	f := r.Bytes("frame")
	if f == nil {
		f = []byte{}
	}
	return f, r.Str("call"), nil
}

// Put implements TxStore (the first answer of an id stays).
func (t DBTx) Put(xuid uint64, id, call string, frame []byte, at time.Time) error {
	return t.DB.Do(func(tx *db.Tx) error {
		_, err := tx.Exec(`INSERT INTO lsp_transactions (xuid, id, call, frame, at) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (xuid, id) DO NOTHING`,
			int64(xuid), id, call, frame, at.UTC())
		return err
	})
}

// TxIDs are the spellings of a Reconcile transactionId under which the call may have been stored: the 16 bytes as they are on the wire,
// and with the first three groups byte-swapped. X-TransactionId prints the GUID as %08x%04x%04x%02x... (Data1, Data2, Data3 as numbers,
// FM6 header builder 0x82ef80) [C]; whether the xtsw writer puts those three groups on the wire big endian (then the spellings agree) is
// not traced in FM6 [I], so both are tried.
func TxIDs(g xtsw.GUID) []string {
	a := hex.EncodeToString(g[:])
	var sw [16]byte
	copy(sw[:], g[:])
	sw[0], sw[1], sw[2], sw[3] = g[3], g[2], g[1], g[0]
	sw[4], sw[5] = g[5], g[4]
	sw[6], sw[7] = g[7], g[6]
	b := hex.EncodeToString(sw[:])
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

// registerCore installs the calls of the Xls framework itself, which every title shares.
func registerCore(s *Server) {
	const txService = "Xls.WebServices.Transaction"
	if !s.Cat.Has(txService, "Reconcile") {
		s.Cat.MustAdd(txService, "Reconcile", "transactionId:guid, cbBufferSize:i32", "WebRequestPayload:blob, cbMaxAvailable:i32")
	}
	s.Register(txService, "Reconcile", func(c *Ctx) (*xtsw.Struct, error) {
		if c.Req == nil || c.UserID == 0 {
			return nil, &xtsw.Error{Code: 1, Text: "encore: Reconcile without a transaction id or user"}
		}
		g, _ := c.Req.Get("transactionId").(xtsw.GUID)
		for _, id := range TxIDs(g) {
			frame, call, err := s.Tx.Get(c.UserID, strings.ToLower(id))
			if err != nil {
				return nil, err
			}
			if frame == nil {
				continue
			}
			res := xtsw.NewStruct().Set("cbMaxAvailable", int64(len(frame)))
			if room := c.Req.Int("cbBufferSize"); room > 0 && int64(len(frame)) > room {
				// Too big for the client's buffer: say how big it is and send nothing [G: the client's retry path is not traced].
				c.Logf("Reconcile %s (%s): answer of %d bytes does not fit the client's %d", id, call, len(frame), room)
				return res.Set("WebRequestPayload", []byte{}), nil
			}
			c.Logf("Reconcile %s: sent the %d-byte answer %s got", id, len(frame), call)
			return xtsw.NewStruct().Set("WebRequestPayload", frame).Set("cbMaxAvailable", int64(len(frame))), nil
		}
		// An id this server never answered: the call never reached it, so there is nothing to replay [G: what the client does with the
		// error, keep or drop the log entry, is not traced].
		return nil, &xtsw.Error{Code: 1, Text: "encore: unknown transaction"}
	})
}
