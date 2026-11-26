package fm6

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"fm6mp/encore/lsp"
	"fm6mp/encore/xtsw"
)

// schemaTableEnv names the research machine's descriptor table; the test that reads it is skipped without it (the table is game-derived
// and never in the repository).
const schemaTableEnv = "FM6_SCHEMA_TABLE"

func newTest(t *testing.T, p Policy) *lsp.Server {
	t.Helper()
	s, _, err := NewServer(nil, Options{SchemaTable: os.Getenv(schemaTableEnv), Policy: p})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(t *testing.T, s *lsp.Server, class, method string, req *xtsw.Struct, hdr map[string]string) (uint32, *xtsw.Struct) {
	t.Helper()
	c := s.Cat.Lookup(class, method)
	var body []byte
	if c != nil && req != nil {
		var err error
		if body, err = xtsw.Encode(c.Params, req); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(http.MethodPost, LSPPath, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5"
	r.Header.Set(lsp.HostHeader, LSPHost)
	r.Header.Set("X-ClassName", class+", Forza.WebServices")
	r.Header.Set("X-Method", method)
	r.Header.Set("X-TitleID", "1694054782")
	r.Header.Set(ExeHeader, ExeSHA256)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	res, _, _, payload, err := xtsw.ParseFrame(w.Body.Bytes())
	if err != nil {
		t.Fatalf("%s.%s: %v", class, method, err)
	}
	if res != xtsw.ResultOK || c == nil {
		return res, nil
	}
	out, rest, err := xtsw.Decode(c.Results, payload)
	if err != nil || rest != 0 {
		t.Fatalf("%s.%s results: %v (rest %d)", class, method, err, rest)
	}
	return res, out
}

func logonRequest(s *lsp.Server, xuid uint64, tag string) *xtsw.Struct {
	c := s.Cat.Lookup("Forza.WebServices.User", "Logon")
	lg := xtsw.DefaultStruct(c.Params[0].Fields)
	lg.Set("xuid", xuid).Set("gamerTag", tag).Set("currentCareerLevel", int64(12)).Set("region", int64(3)).Set("macAddress", make([]byte, 6))
	lg.Set("clientProfile", xtsw.NewStruct().Set("profileId", make([]byte, 24)).Set("transactionCount", int64(4)))
	return xtsw.NewStruct().Set("loginData", lg)
}

func TestLogon(t *testing.T) {
	s := newTest(t, DefaultPolicy)
	res, out := call(t, s, "Forza.WebServices.User", "Logon", logonRequest(s, 0x9000000000042, "SomeDriverWithALongName"), map[string]string{"X-UserId": "0x9000000000042"})
	if res != xtsw.ResultOK {
		t.Fatalf("Logon refused: %d", res)
	}
	rd := out.Sub("responseData")
	ud := rd.Sub("userData")
	if !rd.Bool("isProfileValid") || ud.Uint("qwXuid") != 0x9000000000042 || ud.Str("wzGamerTag") != "SomeDriverWithA" || ud.Int("currentCareerLevel") != 12 {
		t.Fatalf("logon answer: %+v / %+v", rd.Vals, ud.Vals)
	}
	if n := len(rd.List("permissions")); n != 255 {
		t.Fatalf("%d permissions", n)
	}
	if rd.Int("featureAreasBanMask") != 0 || rd.Int("userFlags") != 0 {
		t.Fatal("ban mask or user flags set")
	}
	if len(rd.Sub("gameplayLogConfig").Bytes("Throttle")) != throttleBytes {
		t.Fatal("throttle size")
	}
	if rd.Int("notificationPollIntervalSeconds") == 0 {
		t.Fatal("poll interval 0 makes the client poll in a loop")
	}
}

func TestLogonWithoutXuid(t *testing.T) {
	s := newTest(t, DefaultPolicy)
	if res, _ := call(t, s, "Forza.WebServices.User", "Logon", logonRequest(s, 0, ""), nil); res != xtsw.ResultError {
		t.Fatal("a Logon without an xuid was accepted")
	}
}

func TestGameSettingsAreClientDefaults(t *testing.T) {
	s := newTest(t, DefaultPolicy)
	_, out := call(t, s, "Forza.WebServices.GameSettings", "GetGameSettings", nil, nil)
	g := out.Sub("gameSettings")
	mp := g.Sub("MultiplayerFeatureSettings")
	if g.Sub("CardsFeatureSettings").Bool("TokensEnabledForPacks") || g.Sub("EconomyFeatureSettings").Bool("TokensEnabled") ||
		g.Sub("DrivatarFeatureSettings").Int("MaximumLiveriesPerRace") != 23 ||
		mp.Int("RoundTripTimeThreshold") != 300 || mp.Int("SoftServerLatencyCap") != 300 || mp.Int("HardServerLatencyCap") != 700 {
		t.Fatalf("game settings: %+v", g.Vals)
	}
}

func TestPermissionsAndNotifications(t *testing.T) {
	s := newTest(t, DefaultPolicy)
	_, out := call(t, s, "Forza.WebServices.User", "GetPermissionsTable", xtsw.NewStruct().Set("maxPermissions", int64(0x100)), nil)
	if len(out.List("permissions")) != 255 || out.Int("featureAreasBanMask") != 0 {
		t.Fatalf("permissions: %d", len(out.List("permissions")))
	}
	_, out = call(t, s, "Xls.WebServices.Notifications", "StartNewSession", nil, nil)
	if out.Int("nextRetrieveSeconds") == 0 {
		t.Fatal("StartNewSession poll 0")
	}
	_, out = call(t, s, "Xls.WebServices.Notifications", "RetrieveForUser", xtsw.NewStruct().Set("nonce", int64(1)).Set("maxResults", int64(10)).Set("cbParameterBlockSize", int64(100)), nil)
	if out.Int("nextRetrieveSeconds") == 0 || len(out.List("results")) != 0 {
		t.Fatal("RetrieveForUser")
	}
	for _, m := range [][2]string{{"Xls.WebServices.User", "SetFriends"}, {"Forza.WebServices.OnlineProfile", "UpdateAll"}, {"Forza.WebServices.GameplayLog", "Write"}} {
		if res, _ := call(t, s, m[0], m[1], nil, nil); res != xtsw.ResultOK {
			t.Errorf("%s.%s refused", m[0], m[1])
		}
	}
}

func TestPolicy(t *testing.T) {
	s := newTest(t, DefaultPolicy)
	// Mods allowed, but no ruleset of record yet: the call errors so the game keeps its own rules, and tokens stay off.
	if res, _ := call(t, s, "Forza.WebServices.Cards", "GetCardsRuleset", nil, nil); res != xtsw.ResultError {
		t.Fatal("an all-default card ruleset was served")
	}
	if why := s.Failing("Forza.WebServices.Cards", "GetCardsRuleset"); why == "Mods are off on this server" {
		t.Fatal("the default policy shuts Mods out")
	}
	if res, _ := call(t, s, "Forza.WebServices.User", "TwoPhaseConsumeForzaAsset", nil, nil); res != xtsw.ResultError {
		t.Fatal("token spend served")
	}
	// A client that does not report the retail exe gets nothing, not even Logon.
	res, _ := call(t, s, "Forza.WebServices.User", "Logon", logonRequest(s, 0x9000000000042, "A"), map[string]string{ExeHeader: "00"})
	if res != xtsw.ResultError {
		t.Fatal("a modified exe signed in")
	}
	// The switches flipped: Mods refused as a policy, and any exe accepted.
	s2 := newTest(t, Policy{InGameMods: false})
	if s2.Failing("Forza.WebServices.Cards", "GetCardsRuleset") != "Mods are off on this server" || s2.ClientCheck != nil {
		t.Fatal("policy switches ignored")
	}
}

func TestSchemaTable(t *testing.T) {
	p := os.Getenv(schemaTableEnv)
	if p == "" {
		t.Skip(schemaTableEnv + " not set")
	}
	cat := lsp.NewCatalogue()
	n, skipped, err := cat.LoadSchemaTable(p, Prefixes)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d calls loaded, %d rows skipped", n, len(skipped))
	for _, s := range skipped {
		t.Logf("skipped: %s", s)
	}
	for _, m := range [][2]string{{"Forza.WebServices.User", "Logon"}, {"Forza.WebServices.Cards", "GetCardsRuleset"}, {"Forza.WebServices.Hopper", "GetListEx"},
		{"Xls.WebServices.Transaction", "Reconcile"}, {"Xls.WebServices.User", "SetFriends"}, {"Forza.WebServices.OnlineProfile", "UpdateAllTables"}} {
		if !cat.Has(m[0], m[1]) {
			t.Errorf("%s.%s missing", m[0], m[1])
		}
	}
	// The built-in schemas are the table's, field for field.
	for _, b := range builtins {
		c := cat.Lookup(b.service, b.method)
		if c == nil {
			continue
		}
		if b.params != "-" && xtsw.SpecOf(c.Params) != xtsw.SpecOf(xtsw.MustParse(lsp.NormalizeSpec(b.params))) {
			t.Errorf("%s.%s parameters differ from the table", b.service, b.method)
		}
		if b.results != "-" && xtsw.SpecOf(c.Results) != xtsw.SpecOf(xtsw.MustParse(lsp.NormalizeSpec(b.results))) {
			t.Errorf("%s.%s results differ from the table", b.service, b.method)
		}
	}
}
