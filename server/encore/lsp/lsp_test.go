package lsp

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fm6mp/encore/accounts"
	"fm6mp/encore/saves"
	"fm6mp/encore/xtsw"
)

func TestNormalizeSpec(t *testing.T) {
	cases := map[string]string{
		"friendXuids[u64]":                     "friendXuids[]:u64",
		"a:u8,b:string(32)":                    "a:u8, b:string(32)",
		"x[{a:i32,b{c:u8}}],y[guid],z{w[i64]}": "x[]{a:i32, b{c:u8}}, y[]:guid, z{w[]:i64}",
		"a:u8, list[]:u64, objs[]{x:i32}":      "a:u8, list[]:u64, objs[]{x:i32}",
		"n[{o[{p:u8}],q:bool}]":                "n[]{o[]{p:u8}, q:bool}",
		"-":                                    "-",
		"tags[string(130)]":                    "tags[]:string(130)",
	}
	for in, want := range cases {
		if got := NormalizeSpec(in); got != want {
			t.Errorf("NormalizeSpec(%q) = %q, want %q", in, got, want)
		}
		if _, err := xtsw.ParseFields(NormalizeSpec(in)); err != nil {
			t.Errorf("%q does not parse after normalizing: %v", in, err)
		}
	}
}

func TestLoadSchemaTable(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "t.tsv")
	table := "call\tkind\tentry_rva\thas_wrapper\tfull_schema\n" +
		"FooBarGetThing_Parameters\tParameters\t1\tyes\tid:i32\n" +
		"FooBarGetThing_Results\tResults\t2\tyes\titems[{a:u8}],n:u32\n" +
		"FooOnlyResults_Results\tResults\t3\tyes\tx:bool\n" +
		"NopeX_Results\tResults\t4\tno\tx:bool\n" +
		"FooBad_Results\tResults\t5\tno\tx:tb\n"
	os.WriteFile(p, []byte(table), 0o644)
	cat := NewCatalogue()
	n, skipped, err := cat.LoadSchemaTable(p, []Prefix{{"FooBar", "Svc.FooBar"}, {"Foo", "Svc.Foo"}})
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(skipped) != 2 {
		t.Fatalf("added %d, skipped %v", n, skipped)
	}
	c := cat.Lookup("Svc.FooBar, Asm", "GetThing")
	if c == nil || len(c.Params) != 1 || len(c.Results) != 2 || c.Results[0].Kind != xtsw.KArray {
		t.Fatalf("GetThing: %+v", c)
	}
	if c := cat.Lookup("Svc.Foo", "OnlyResults"); c == nil || len(c.Params) != 0 || len(c.Results) != 1 {
		t.Fatalf("OnlyResults: %+v", c)
	}
}

func post(t *testing.T, s *Server, class, method string, hdr map[string]string, body []byte) (*httptest.ResponseRecorder, uint32, uint32, []byte) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/Services.Test/o.xtsw", bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set(HostHeader, "gameservices.test.forzamotorsport.net")
	r.Header.Set("X-ClassName", class+", Asm")
	r.Header.Set("X-Method", method)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	res, code, _, payload, err := xtsw.ParseFrame(w.Body.Bytes())
	if err != nil && w.Code == http.StatusOK && w.Header().Get("Content-Type") == ContentType {
		t.Fatalf("frame: %v", err)
	}
	return w, res, code, payload
}

func testServer() *Server {
	cat := NewCatalogue()
	cat.MustAdd("Svc.Money", "Pay", "amount:u32", "credit:u32")
	s := New(Title{Name: "Test", Slug: "test", SaveMagic: "TST1\n"}, cat, nil)
	calls := 0
	s.Register("Svc.Money", "Pay", func(c *Ctx) (*xtsw.Struct, error) {
		calls++
		return xtsw.NewStruct().Set("credit", c.Req.Int("amount")+int64(calls)), nil
	})
	return s
}

func TestTransactionReplayAndReconcile(t *testing.T) {
	s := testServer()
	body, _ := xtsw.Encode(s.Cat.Lookup("Svc.Money", "Pay").Params, xtsw.NewStruct().Set("amount", int64(100)))
	g, _ := xtsw.ParseGUID("00112233-4455-6677-8899-aabbccddeeff")
	id := TxIDs(g)[0]
	hdr := map[string]string{"X-UserId": "0x9000000000001", "X-TransactionId": id}
	_, res, _, p1 := post(t, s, "Svc.Money", "Pay", hdr, body)
	_, _, _, p2 := post(t, s, "Svc.Money", "Pay", hdr, body)
	if res != xtsw.ResultOK || !bytes.Equal(p1, p2) {
		t.Fatalf("a repeated transaction must get the first answer: %x vs %x", p1, p2)
	}
	out, _, _ := xtsw.Decode(s.Cat.Lookup("Svc.Money", "Pay").Results, p1)
	if out.Int("credit") != 101 {
		t.Fatalf("credit %d", out.Int("credit"))
	}
	// Reconcile with the GUID: the payload is the frame the call got.
	rc := s.Cat.Lookup("Xls.WebServices.Transaction", "Reconcile")
	rb, _ := xtsw.Encode(rc.Params, xtsw.NewStruct().Set("transactionId", g).Set("cbBufferSize", int64(4096)))
	_, res, _, rp := post(t, s, "Xls.WebServices.Transaction", "Reconcile", map[string]string{"X-UserId": "0x9000000000001"}, rb)
	if res != xtsw.ResultOK {
		t.Fatalf("reconcile result %d", res)
	}
	ro, _, _ := xtsw.Decode(rc.Results, rp)
	_, _, _, inner, err := xtsw.ParseFrame(ro.Bytes("WebRequestPayload"))
	if err != nil || !bytes.Equal(inner, p1) || ro.Int("cbMaxAvailable") != int64(len(ro.Bytes("WebRequestPayload"))) {
		t.Fatalf("reconcile payload: %v %x", err, ro.Bytes("WebRequestPayload"))
	}
	// Another user's id is unknown.
	_, res, _, _ = post(t, s, "Xls.WebServices.Transaction", "Reconcile", map[string]string{"X-UserId": "0x9000000000002"}, rb)
	if res != xtsw.ResultError {
		t.Fatalf("unknown transaction answered %d", res)
	}
}

func TestFailAndUnknown(t *testing.T) {
	s := testServer()
	s.Cat.MustAdd("Svc.Cards", "Rules", "-", "n:u8")
	s.Fail("Svc.Cards", "Rules", "off")
	if _, res, _, _ := post(t, s, "Svc.Cards", "Rules", nil, nil); res != xtsw.ResultError {
		t.Fatal("a refused call was answered")
	}
	if _, res, _, _ := post(t, s, "Svc.Nope", "X", nil, nil); res != xtsw.ResultError {
		t.Fatal("an unknown call was answered")
	}
	s.Cat.MustAdd("Svc.Plain", "Get", "-", "n:u8, s:string")
	_, res, _, p := post(t, s, "Svc.Plain", "Get", nil, nil)
	if res != xtsw.ResultOK || len(p) != 5 {
		t.Fatalf("all-default answer: %d %x", res, p)
	}
}

type fakeAccounts map[string]accounts.Account

func (f fakeAccounts) Authenticate(tok string) (*accounts.Account, error) {
	a, ok := f[tok]
	if !ok {
		return nil, &accounts.Error{Status: 401, Code: "invalid_token", Message: "no"}
	}
	return &a, nil
}

type fakeSaves struct{ runs map[uint64]int64 }

func (f *fakeSaves) BeginRun(x uint64, _ string) (int64, []saves.Head, error) {
	f.runs[x]++
	return f.runs[x], nil, nil
}
func (f *fakeSaves) CurrentRun(x uint64) (int64, error) { return f.runs[x], nil }
func (f *fakeSaves) File(uint64, string, uint64, string) ([]byte, error) {
	return nil, nil
}
func (f *fakeSaves) Put(uint64, int64, string, uint64, uint64, bool, []byte, map[string][]byte) (bool, error) {
	return false, errors.New("not in this test")
}
func (f *fakeSaves) Delete(uint64, int64, string, uint64) error { return nil }

func TestGate(t *testing.T) {
	s := testServer()
	s.Accounts = fakeAccounts{"fh2.good": {XUID: 0x9000000000007, GamerTag: "Seven"}}
	fs := &fakeSaves{runs: map[uint64]int64{}}
	s.Saves = fs
	body, _ := xtsw.Encode(s.Cat.Lookup("Svc.Money", "Pay").Params, xtsw.NewStruct().Set("amount", int64(1)))
	// No token: refused with an error frame.
	if _, res, _, _ := post(t, s, "Svc.Money", "Pay", nil, body); res != xtsw.ResultError {
		t.Fatal("served without a token")
	}
	// A token but no save run yet: refused.
	if _, res, _, _ := post(t, s, "Svc.Money", "Pay", map[string]string{accounts.Header: "fh2.good"}, body); res != xtsw.ResultError {
		t.Fatal("served without a save run")
	}
	// The helper starts a run.
	r := httptest.NewRequest(http.MethodPost, "/test/v1/saves/runs", bytes.NewReader([]byte(`{"client":"t"}`)))
	r.RemoteAddr = "127.0.0.1:9"
	r.Header.Set(accounts.Header, "fh2.good")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"run":1`)) {
		t.Fatalf("run: %d %s", w.Code, w.Body.String())
	}
	// The current run is served, and X-UserId is the account's, not what the client said.
	var seen uint64
	s.Register("Svc.Money", "Pay", func(c *Ctx) (*xtsw.Struct, error) { seen = c.UserID; return nil, nil })
	hdr := map[string]string{accounts.Header: "fh2.good", RunHeader: "1", "X-UserId": "0x1"}
	if _, res, _, _ := post(t, s, "Svc.Money", "Pay", hdr, body); res != xtsw.ResultOK || seen != 0x9000000000007 {
		t.Fatalf("current run: result %d, user %#x", res, seen)
	}
	// A newer run replaces it.
	fs.runs[0x9000000000007] = 2
	s.runs.m = map[uint64]runEnt{}
	if _, res, _, _ := post(t, s, "Svc.Money", "Pay", hdr, body); res != xtsw.ResultError {
		t.Fatal("an old run was served")
	}
}

func TestClientCheckAndLoopback(t *testing.T) {
	s := testServer()
	s.ClientCheck = func(r *http.Request) error {
		if r.Header.Get("X-Ok") != "1" {
			return errors.New("modified client")
		}
		return nil
	}
	body, _ := xtsw.Encode(s.Cat.Lookup("Svc.Money", "Pay").Params, xtsw.NewStruct().Set("amount", int64(1)))
	if _, res, _, _ := post(t, s, "Svc.Money", "Pay", nil, body); res != xtsw.ResultError {
		t.Fatal("client check not applied")
	}
	if _, res, _, _ := post(t, s, "Svc.Money", "Pay", map[string]string{"X-Ok": "1"}, body); res != xtsw.ResultOK {
		t.Fatal("a passing client was refused")
	}
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.RemoteAddr = "10.0.0.5:1"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("remote peer got %d", w.Code)
	}
}

func TestMemoryTxKeepsFirst(t *testing.T) {
	m := NewMemoryTx()
	m.Put(1, "a", "X.Y", []byte{1}, time.Now())
	m.Put(1, "a", "X.Y", []byte{2}, time.Now())
	if f, _, _ := m.Get(1, "a"); !bytes.Equal(f, []byte{1}) {
		t.Fatalf("got %x", f)
	}
}
