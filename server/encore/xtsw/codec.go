package xtsw

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// GUID is 16 bytes in wire order.
type GUID [16]byte

// String formats the GUID in the Windows registry form, reading the first three groups big endian as they are on the wire.
func (g GUID) String() string {
	return fmt.Sprintf("%08x-%04x-%04x-%s-%s", binary.BigEndian.Uint32(g[0:4]), binary.BigEndian.Uint16(g[4:6]), binary.BigEndian.Uint16(g[6:8]),
		hex.EncodeToString(g[8:10]), hex.EncodeToString(g[10:16]))
}

// ParseGUID parses "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx".
func ParseGUID(s string) (GUID, error) {
	var g GUID
	h := strings.ReplaceAll(strings.Trim(s, "{}"), "-", "")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 16 {
		return g, fmt.Errorf("bad guid %q", s)
	}
	copy(g[:], b)
	return g, nil
}

// Struct is a decoded struct: its fields in schema order. Integers are int64 (u64/u64b are uint64), floats float64, strings and datetimes
// string, blobs []byte, guids GUID, nested structs *Struct, arrays []any, bools bool.
type Struct struct {
	Names []string
	Vals  map[string]any
}

// NewStruct makes an empty struct.
func NewStruct() *Struct { return &Struct{Vals: map[string]any{}} }

// Set sets a field (keeping the order of first assignment) and returns the struct for chaining.
func (s *Struct) Set(k string, v any) *Struct {
	if _, ok := s.Vals[k]; !ok {
		s.Names = append(s.Names, k)
	}
	s.Vals[k] = v
	return s
}

// Get returns a field value (nil when absent).
func (s *Struct) Get(k string) any { return s.Vals[k] }

// Has reports whether the field exists.
func (s *Struct) Has(k string) bool { _, ok := s.Vals[k]; return ok }

// Int returns an integer-valued field as int64 (uint64 values are converted).
func (s *Struct) Int(k string) int64 { return AsInt(s.Vals[k]) }

// Uint returns an integer-valued field as uint64.
func (s *Struct) Uint(k string) uint64 { return uint64(AsInt(s.Vals[k])) }

// Str returns a string field.
func (s *Struct) Str(k string) string { v, _ := s.Vals[k].(string); return v }

// Bytes returns a blob field.
func (s *Struct) Bytes(k string) []byte { v, _ := s.Vals[k].([]byte); return v }

// Bool returns a bool field.
func (s *Struct) Bool(k string) bool { v, _ := s.Vals[k].(bool); return v }

// Sub returns a nested struct field.
func (s *Struct) Sub(k string) *Struct { v, _ := s.Vals[k].(*Struct); return v }

// List returns an array field.
func (s *Struct) List(k string) []any { v, _ := s.Vals[k].([]any); return v }

// AsInt converts a decoded integer to int64.
func AsInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case uint64:
		return int64(x)
	case uint32:
		return int64(x)
	case bool:
		if x {
			return 1
		}
	case float64:
		return int64(x)
	}
	return 0
}

// ErrShortRead is returned when the body ends inside a field.
var ErrShortRead = errors.New("short read")

type reader struct {
	d []byte
	p int
}

func (r *reader) take(n int) ([]byte, error) {
	if n < 0 || r.p+n > len(r.d) {
		return nil, ErrShortRead
	}
	b := r.d[r.p : r.p+n]
	r.p += n
	return b, nil
}

func (r *reader) readValue(path string, f *Field) (any, error) {
	wrap := func(err error) error { return fmt.Errorf("%s (%s) at byte %d: %w", path, f.Kind, r.p, err) }
	fixed := func(n int) ([]byte, error) {
		b, err := r.take(n)
		if err != nil {
			return nil, wrap(err)
		}
		return b, nil
	}
	switch f.Kind {
	case KU8:
		b, err := fixed(1)
		if err != nil {
			return nil, err
		}
		return int64(b[0]), nil
	case KU16:
		b, err := fixed(2)
		if err != nil {
			return nil, err
		}
		return int64(binary.BigEndian.Uint16(b)), nil
	case KI16:
		b, err := fixed(2)
		if err != nil {
			return nil, err
		}
		return int64(int16(binary.BigEndian.Uint16(b))), nil
	case KI32:
		b, err := fixed(4)
		if err != nil {
			return nil, err
		}
		return int64(int32(binary.BigEndian.Uint32(b))), nil
	case KU32:
		b, err := fixed(4)
		if err != nil {
			return nil, err
		}
		return int64(binary.BigEndian.Uint32(b)), nil
	case KI64:
		b, err := fixed(8)
		if err != nil {
			return nil, err
		}
		return int64(binary.BigEndian.Uint64(b)), nil
	case KU64, KU64B:
		b, err := fixed(8)
		if err != nil {
			return nil, err
		}
		return binary.BigEndian.Uint64(b), nil
	case KF32:
		b, err := fixed(4)
		if err != nil {
			return nil, err
		}
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), nil
	case KBool:
		b, err := fixed(1)
		if err != nil {
			return nil, err
		}
		return b[0] != 0, nil
	case KString, KDateTime:
		b, err := fixed(4)
		if err != nil {
			return nil, err
		}
		data, err := fixed(int(binary.BigEndian.Uint32(b)))
		if err != nil {
			return nil, err
		}
		if utf8.Valid(data) {
			return string(data), nil
		}
		return strings.ToValidUTF8(string(data), "�"), nil
	case KBlob:
		b, err := fixed(4)
		if err != nil {
			return nil, err
		}
		data, err := fixed(int(binary.BigEndian.Uint32(b)))
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), data...), nil
	case KGUID:
		b, err := fixed(16)
		if err != nil {
			return nil, err
		}
		var g GUID
		copy(g[:], b)
		return g, nil
	case KStruct:
		return r.readStruct(path, f.Fields)
	case KArray:
		b, err := fixed(4)
		if err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint32(b))
		if n < 0 || n > len(r.d) { // each element takes at least one byte on the wire except an empty struct: this only rejects absurd counts
			return nil, wrap(fmt.Errorf("array count %d", n))
		}
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			v, err := r.readValue(fmt.Sprintf("%s[%d]", path, i), f.Elem)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: unsupported kind %d", path, f.Kind)
}

func (r *reader) readStruct(path string, fields []*Field) (*Struct, error) {
	out := NewStruct()
	for _, f := range fields {
		p := f.Name
		if path != "" {
			p = path + "." + f.Name
		}
		v, err := r.readValue(p, f)
		if err != nil {
			return nil, err
		}
		out.Set(f.Name, v)
	}
	return out, nil
}

// Decode reads a body as the given root fields. rest is the number of unread bytes at the end.
func Decode(fields []*Field, data []byte) (s *Struct, rest int, err error) {
	r := &reader{d: data}
	s, err = r.readStruct("", fields)
	if err != nil {
		return nil, 0, err
	}
	return s, len(data) - r.p, nil
}

func be(out *[]byte, v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		*out = append(*out, byte(v>>(8*uint(i))))
	}
}

func intOf(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint64:
		return int64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func writeValue(out *[]byte, path string, f *Field, v any) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%s (%s): %s", path, f.Kind, fmt.Sprintf(format, a...))
	}
	switch f.Kind {
	case KU8, KU16, KI16, KI32, KU32, KI64, KU64, KU64B:
		i, ok := intOf(v)
		if !ok {
			return bad("not an integer (%T)", v)
		}
		if u, isU := v.(uint64); isU {
			if f.Kind != KU64 && f.Kind != KU64B && u > math.MaxInt64 {
				return bad("value %d out of range", u)
			}
		} else {
			lo, hi := int64(0), int64(0)
			switch f.Kind {
			case KU8:
				hi = 0xFF
			case KU16:
				hi = 0xFFFF
			case KI16:
				lo, hi = math.MinInt16, math.MaxInt16
			case KI32:
				lo, hi = math.MinInt32, math.MaxInt32
			case KU32:
				hi = 0xFFFFFFFF
			case KI64:
				lo, hi = math.MinInt64, math.MaxInt64
			case KU64, KU64B:
				lo, hi = 0, math.MaxInt64
			}
			if i < lo || i > hi {
				return bad("value %d out of range", i)
			}
		}
		switch f.Kind {
		case KU8:
			be(out, uint64(i), 1)
		case KU16, KI16:
			be(out, uint64(i), 2)
		case KI32, KU32:
			be(out, uint64(i), 4)
		default:
			be(out, uint64(i), 8)
		}
	case KF32:
		var fl float64
		switch x := v.(type) {
		case float64:
			fl = x
		case float32:
			fl = float64(x)
		default:
			i, ok := intOf(v)
			if !ok {
				return bad("not a number (%T)", v)
			}
			fl = float64(i)
		}
		be(out, uint64(math.Float32bits(float32(fl))), 4)
	case KBool:
		b, ok := v.(bool)
		if !ok {
			i, isInt := intOf(v)
			if !isInt {
				return bad("not a bool (%T)", v)
			}
			b = i != 0
		}
		if b {
			*out = append(*out, 1)
		} else {
			*out = append(*out, 0)
		}
	case KString, KDateTime:
		s, ok := v.(string)
		if !ok {
			return bad("not a string (%T)", v)
		}
		be(out, uint64(len(s)), 4)
		*out = append(*out, s...)
	case KBlob:
		var b []byte
		switch x := v.(type) {
		case []byte:
			b = x
		case string:
			b = []byte(x)
		default:
			return bad("not bytes (%T)", v)
		}
		be(out, uint64(len(b)), 4)
		*out = append(*out, b...)
	case KGUID:
		switch x := v.(type) {
		case GUID:
			*out = append(*out, x[:]...)
		case [16]byte:
			*out = append(*out, x[:]...)
		default:
			return bad("not a guid (%T)", v)
		}
	case KStruct:
		st, ok := v.(*Struct)
		if !ok {
			return bad("not a struct (%T)", v)
		}
		return writeStruct(out, path, f.Fields, st)
	case KArray:
		list, ok := v.([]any)
		if !ok {
			return bad("not a list (%T)", v)
		}
		be(out, uint64(len(list)), 4)
		for i, x := range list {
			if err := writeValue(out, fmt.Sprintf("%s[%d]", path, i), f.Elem, x); err != nil {
				return err
			}
		}
	default:
		return bad("unsupported kind")
	}
	return nil
}

func writeStruct(out *[]byte, path string, fields []*Field, s *Struct) error {
	for _, f := range fields {
		p := f.Name
		if path != "" {
			p = path + "." + f.Name
		}
		v, ok := s.Vals[f.Name]
		if !ok {
			return fmt.Errorf("%s: missing field", p)
		}
		if err := writeValue(out, p, f, v); err != nil {
			return err
		}
	}
	return nil
}

// Encode writes a struct as the given root fields. Every field must be present.
func Encode(fields []*Field, s *Struct) ([]byte, error) {
	var out []byte
	if err := writeStruct(&out, "", fields, s); err != nil {
		return nil, err
	}
	return out, nil
}

// DefaultStruct is a struct with every field at its default value (zeros, empty strings and arrays, "1970-01-01T00:00:00Z").
func DefaultStruct(fields []*Field) *Struct {
	out := NewStruct()
	for _, f := range fields {
		out.Set(f.Name, DefaultValue(f))
	}
	return out
}

// DefaultValue is the zero value of a field.
func DefaultValue(f *Field) any {
	switch f.Kind {
	case KU8, KU16, KI16, KI32, KU32, KI64:
		return int64(0)
	case KU64, KU64B:
		return uint64(0)
	case KF32:
		return float64(0)
	case KBool:
		return false
	case KString:
		return ""
	case KDateTime:
		return "1970-01-01T00:00:00Z"
	case KBlob:
		return []byte{}
	case KGUID:
		return GUID{}
	case KStruct:
		return DefaultStruct(f.Fields)
	case KArray:
		return []any{}
	}
	return nil
}

// Row is one flattened leaf of a decoded struct, for logging and tables.
type Row struct {
	Path  string
	Type  string
	Value string
}

// Flatten lists every leaf of s in schema order (arrays as path[i], blobs and long arrays abbreviated).
func Flatten(fields []*Field, s *Struct) []Row {
	var rows []Row
	flattenStruct(&rows, "", fields, s)
	return rows
}

func flattenStruct(rows *[]Row, path string, fields []*Field, s *Struct) {
	for _, f := range fields {
		p := f.Name
		if path != "" {
			p = path + "." + f.Name
		}
		flattenValue(rows, p, f, s.Vals[f.Name])
	}
}

func flattenValue(rows *[]Row, p string, f *Field, v any) {
	typ := f.Kind.String()
	if f.Max > 0 {
		typ += fmt.Sprintf("(%d)", f.Max)
	}
	switch f.Kind {
	case KStruct:
		if st, ok := v.(*Struct); ok {
			flattenStruct(rows, p, f.Fields, st)
		}
	case KArray:
		list, _ := v.([]any)
		*rows = append(*rows, Row{p, "array", fmt.Sprintf("%d element(s)", len(list))})
		for i, e := range list {
			if i >= 8 {
				*rows = append(*rows, Row{fmt.Sprintf("%s[%d..%d]", p, i, len(list)-1), "...", "(not listed)"})
				break
			}
			flattenValue(rows, fmt.Sprintf("%s[%d]", p, i), f.Elem, e)
		}
	default:
		*rows = append(*rows, Row{p, typ, Format(v)})
	}
}

// Format renders a leaf value for logs.
func Format(v any) string {
	switch x := v.(type) {
	case string:
		if len(x) > 80 {
			return fmt.Sprintf("%q... (%d bytes)", x[:80], len(x))
		}
		return fmt.Sprintf("%q", x)
	case []byte:
		if len(x) > 32 {
			return fmt.Sprintf("%d bytes %s...", len(x), hex.EncodeToString(x[:32]))
		}
		return fmt.Sprintf("%d bytes %s", len(x), hex.EncodeToString(x))
	case uint64:
		return fmt.Sprintf("%d (%#x)", x, x)
	case GUID:
		return x.String()
	case float64:
		return fmt.Sprintf("%g", x)
	}
	return fmt.Sprint(v)
}
