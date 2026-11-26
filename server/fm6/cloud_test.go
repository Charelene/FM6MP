package fm6

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"fm6mp/encore/accounts"
	"fm6mp/encore/db"
	"fm6mp/encore/lsp"
	"fm6mp/encore/saves"
	"fm6mp/encore/xtsw"
)

// TestCloudSignIn runs the whole online gate against PostgreSQL: an FH2MP account and session, a save run started by the helper, a save
// revision uploaded and read back, then the game's Logon with the run (accepted) and without it or with another account's xuid (refused).
// It needs ENCORE_TEST_PG_DSN (a database it may write; it creates the FH2MP tables in a schema of its own).
func TestCloudSignIn(t *testing.T) {
	dsn := os.Getenv("ENCORE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ENCORE_TEST_PG_DSN not set")
	}
	stamp := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	own, fh2 := "fm6t"+stamp, "fh2t"+stamp
	d, err := db.Open(dsn, own)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const xuid = 0x9000000000123
	token := "fh2.test-token-" + stamp
	h := sha256.Sum256([]byte(token))
	now := float64(time.Now().Unix())
	err = d.Do(func(tx *db.Tx) error {
		for _, q := range []string{
			"CREATE SCHEMA " + fh2,
			"CREATE TABLE " + fh2 + ".accounts (xuid BIGINT PRIMARY KEY, gamertag TEXT, banned_at DOUBLE PRECISION, ban_until DOUBLE PRECISION, ban_reason TEXT)",
			"CREATE TABLE " + fh2 + ".auth_sessions (token_hash BYTEA PRIMARY KEY, xuid BIGINT, expires DOUBLE PRECISION, hard_expires DOUBLE PRECISION, last_used DOUBLE PRECISION, revoked INT)",
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO "+fh2+".accounts VALUES ($1, 'CloudDriver', NULL, NULL, '')", int64(xuid)); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO "+fh2+".auth_sessions VALUES ($1, $2, $3, $4, $5, 0)", h[:], int64(xuid), now+3600, now+7200, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Do(func(tx *db.Tx) error {
		tx.Exec("DROP SCHEMA " + fh2 + " CASCADE")
		_, err := tx.Exec("DROP SCHEMA " + own + " CASCADE")
		return err
	})

	s, _, err := NewServer(nil, Options{Policy: DefaultPolicy})
	if err != nil {
		t.Fatal(err)
	}
	s.Tx = lsp.DBTx{DB: d}
	if err := s.UseAccounts(d, fh2); err != nil {
		t.Fatal(err)
	}
	helper := func(method, path string, body []byte, run string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:7"
		r.Header.Set(accounts.Header, token)
		if run != "" {
			r.Header.Set(lsp.RunHeader, run)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := helper(http.MethodPost, "/fm6mp/v1/saves/runs", []byte(`{"client":"test"}`), ""); w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"run":1`)) {
		t.Fatalf("begin run: %d %s", w.Code, w.Body.String())
	}
	blob := []byte("profile bytes")
	sum := sha256.Sum256(blob)
	marker := []byte(fmt.Sprintf("Azimuth complete save revision v2\nblobs 1\n%s %d ProfileData\n", hex.EncodeToString(sum[:]), len(blob)))
	put := saves.EncodeRevision(Title.SaveMagic, marker, []string{"ProfileData"}, [][]byte{blob})
	if w := helper(http.MethodPut, "/fm6mp/v1/saves/User_9000000000123/0000000000000001?base=none", put, "1"); w.Code != 200 {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	if w := helper(http.MethodGet, "/fm6mp/v1/saves/User_9000000000123/0000000000000001/ProfileData", nil, "1"); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), blob) {
		t.Fatalf("get: %d %q", w.Code, w.Body.String())
	}
	if w := helper(http.MethodPut, "/fm6mp/v1/saves/User_9000000000123/0000000000000002?base=0000000000000001", put[:len(put)-3], "1"); w.Code != 400 {
		t.Fatalf("a cut body was accepted: %d", w.Code)
	}

	logonAs := func(x uint64, run string) uint32 {
		res, _ := call(t, s, "Forza.WebServices.User", "Logon", logonRequest(s, x, "whatever"), map[string]string{accounts.Header: token, lsp.RunHeader: run})
		return res
	}
	if logonAs(xuid, "1") != xtsw.ResultOK {
		t.Fatal("the account's game with the current run was refused")
	}
	if logonAs(xuid, "") != xtsw.ResultError {
		t.Fatal("a game that did not start from the cloud save signed in")
	}
	if logonAs(0x9000000000999, "1") != xtsw.ResultError {
		t.Fatal("a game playing another profile signed in")
	}
	// A second start (a newer run) shuts the first game out.
	if w := helper(http.MethodPost, "/fm6mp/v1/saves/runs", []byte(`{"client":"test2"}`), ""); w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"run":2`)) {
		t.Fatalf("second run: %d %s", w.Code, w.Body.String())
	}
	if logonAs(xuid, "1") != xtsw.ResultError {
		t.Fatal("the replaced run still signed in")
	}
	if w := helper(http.MethodPut, "/fm6mp/v1/saves/User_9000000000123/0000000000000002?base=0000000000000001", put, "1"); w.Code != 409 {
		t.Fatalf("the replaced run wrote a save: %d %s", w.Code, w.Body.String())
	}
	// The gamertag is the account's, whatever the game sent.
	_, out := call(t, s, "Forza.WebServices.User", "Logon", logonRequest(s, xuid, "whatever"), map[string]string{accounts.Header: token, lsp.RunHeader: "2"})
	if out == nil || out.Sub("responseData").Sub("userData").Str("wzGamerTag") != "CloudDriver" {
		t.Fatal("Logon did not answer with the account's gamertag")
	}
}
