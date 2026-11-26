package xtsw

import (
	"bytes"
	"encoding/hex"
	"math"
	"strings"
	"testing"
)

func TestParseSpecRoundTrip(t *testing.T) {
	specs := []string{
		"a:u8, b:u16, c:i16, d:i32, e:u32, f:i64, g:u64, h:u64b, i:f32?, j:bool, k:string, l:string(32), m:blob, n:blob(6), o:guid, p:datetime",
		"s{a:u8, t{b:i32}}, arr[]:u64, objs[]{x:i32, y:string(10)}",
	}
	for _, sp := range specs {
		fs, err := ParseFields(sp)
		if err != nil {
			t.Fatalf("%q: %v", sp, err)
		}
		if got := SpecOf(fs); got != sp {
			t.Errorf("round trip:\n got %s\nwant %s", got, sp)
		}
	}
	for _, bad := range []string{"a", "a:nope", "a{b:u8", "a:u8,, b:u8", "a:string(x)", "a:u8 b:u8"} {
		if _, err := ParseFields(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
	if fs, err := ParseFields("-"); err != nil || fs != nil {
		t.Errorf("dash: %v %v", fs, err)
	}
}

func TestAllKindsRoundTrip(t *testing.T) {
	fs := MustParse("a:u8, b:u16, c:i16, d:i32, e:u32, f:i64, g:u64, h:u64b, i:f32?, j:bool, k:string, m:blob, o:guid, p:datetime, s{x:i32}, arr[]:u32, objs[]{n:string}")
	g, _ := ParseGUID("01020304-0506-0708-090a-0b0c0d0e0f10")
	in := NewStruct().Set("a", int64(255)).Set("b", int64(65535)).Set("c", int64(-2)).Set("d", int64(-5)).Set("e", int64(0xFFFFFFFF)).
		Set("f", int64(math.MinInt64)).Set("g", uint64(math.MaxUint64)).Set("h", math.Float64bits(1.5)).Set("i", 0.25).Set("j", true).
		Set("k", "héllo").Set("m", []byte{1, 2, 3}).Set("o", g).Set("p", "2018-06-05T12:00:00.000Z").
		Set("s", NewStruct().Set("x", int64(7))).Set("arr", []any{int64(1), int64(2)}).
		Set("objs", []any{NewStruct().Set("n", "a"), NewStruct().Set("n", "b")})
	b, err := Encode(fs, in)
	if err != nil {
		t.Fatal(err)
	}
	out, rest, err := Decode(fs, b)
	if err != nil || rest != 0 {
		t.Fatalf("decode: %v rest=%d", err, rest)
	}
	b2, err := Encode(fs, out)
	if err != nil || !bytes.Equal(b, b2) {
		t.Fatalf("re-encode differs: %v\n%x\n%x", err, b, b2)
	}
	if out.Int("c") != -2 || out.Int("d") != -5 || out.Uint("g") != math.MaxUint64 || out.Str("k") != "héllo" || out.Sub("s").Int("x") != 7 {
		t.Errorf("values wrong: %+v", out.Vals)
	}
	if g.String() != "01020304-0506-0708-090a-0b0c0d0e0f10" {
		t.Errorf("guid string %s", g)
	}
}

func TestWireBytes(t *testing.T) {
	fs := MustParse("a:u16, b:string, c:bool, d:i32, e[]:u8")
	b, _ := Encode(fs, NewStruct().Set("a", int64(0x0102)).Set("b", "hi").Set("c", true).Set("d", int64(-1)).Set("e", []any{int64(9)}))
	want := "0102" + "00000002" + "6869" + "01" + "ffffffff" + "00000001" + "09"
	if hex.EncodeToString(b) != want {
		t.Errorf("got %x want %s", b, want)
	}
}

func TestEncodeErrors(t *testing.T) {
	fs := MustParse("a:u8, b:i32")
	if _, err := Encode(fs, NewStruct().Set("a", int64(256)).Set("b", int64(0))); err == nil {
		t.Error("u8 overflow accepted")
	}
	if _, err := Encode(fs, NewStruct().Set("a", int64(1)).Set("b", int64(math.MaxInt32+1))); err == nil {
		t.Error("i32 overflow accepted")
	}
	if _, err := Encode(fs, NewStruct().Set("a", int64(1))); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("missing field: %v", err)
	}
}

func TestDecodeShort(t *testing.T) {
	fs := MustParse("a:u32, b:string")
	if _, _, err := Decode(fs, []byte{0, 0, 0, 1, 0, 0, 0, 5, 'a'}); err == nil {
		t.Error("short string accepted")
	}
	if _, _, err := Decode(MustParse("a[]:u8"), []byte{0xff, 0xff, 0xff, 0xff}); err == nil {
		t.Error("absurd array count accepted")
	}
}

func TestDefaults(t *testing.T) {
	fs := MustParse("a:u8, b:string, s{x:guid, d:datetime}, arr[]:i32")
	d := DefaultStruct(fs)
	b, err := Encode(fs, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, rest, err := Decode(fs, b); err != nil || rest != 0 {
		t.Fatal(err, rest)
	}
	if d.Sub("s").Str("d") != "1970-01-01T00:00:00Z" {
		t.Error("default datetime")
	}
}

func TestFrame(t *testing.T) {
	f := Frame(ResultOK, 0, "", []byte{1, 2, 3})
	if hex.EncodeToString(f) != "000000000000000000000000010203" {
		t.Errorf("ok frame %x", f)
	}
	e := ErrorFrame(7, "bad")
	if hex.EncodeToString(e) != "000000020000000700000003"+hex.EncodeToString([]byte("bad")) {
		t.Errorf("error frame %x", e)
	}
	r, c, txt, p, err := ParseFrame(e)
	if err != nil || r != 2 || c != 7 || txt != "bad" || len(p) != 0 {
		t.Errorf("parse: %v %v %v %q %v", r, c, txt, p, err)
	}
	if _, _, _, _, err := ParseFrame(e[:11]); err == nil {
		t.Error("short header accepted")
	}
}
