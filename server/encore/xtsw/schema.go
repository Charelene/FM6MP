// Package xtsw is the codec of the Turn 10 "bin/xtsw" web-service format (the "Xls" client of the Xbox One Forza games).
//
// Carried over unchanged from the FH3MP server (internal/xtsw), where it was recovered from Xls::BinaryReader in Forza Horizon 3. Forza
// Motorsport 6 1.0.0.44 uses the same body format: its Xls client has no envelope or cipher and its descriptors use the same type codes
// (FM6 online-services notes, section 1.2).
//
// Wire format (all big endian; recovered from Xls::BinaryReader in the exe and checked against a real captured Logon request, see the tests):
//
//	type code  schema name  wire
//	0x00       u8           1 byte
//	0x01       u16          2 bytes
//	0x02       i16          2 bytes
//	0x03       i32          4 bytes
//	0x04       u32          4 bytes
//	0x05       i64          8 bytes
//	0x06       u64          8 bytes
//	0x07       f32?         4 bytes (IEEE float)
//	0x09       string       u32 byte count + UTF-8 bytes (no terminator)
//	0x0c       struct       its fields in order, no prefix
//	0x0e       array        u32 count + elements
//	0x10       datetime     a string "YYYY-MM-DDTHH:MM:SS[.fff]Z" (Xls::BinaryReader::ReadDateTime, exe RVA 0x1789fb0)
//	0x11       bool         1 byte
//	0x12       guid         16 raw bytes
//	0x13       u64b         8 bytes (a double's bit pattern carried as u64)
//	0x14       blob         u32 byte count + bytes
//
// A request body is the <Call>_Parameters struct, a response body is the <Call>_Results struct; both are a list of root fields (the
// exe wraps most calls' data in one root struct field such as loginData / responseData, which is encoded inline like any nested struct).
package xtsw

import (
	"fmt"
	"strconv"
	"strings"
)

// Kind is the schema type of a field.
type Kind uint8

// Field kinds.
const (
	KU8 Kind = iota
	KU16
	KI16
	KI32
	KU32
	KI64
	KU64
	KU64B
	KF32
	KBool
	KString
	KBlob
	KGUID
	KDateTime
	KStruct
	KArray
)

var kindNames = map[Kind]string{KU8: "u8", KU16: "u16", KI16: "i16", KI32: "i32", KU32: "u32", KI64: "i64", KU64: "u64", KU64B: "u64b", KF32: "f32?",
	KBool: "bool", KString: "string", KBlob: "blob", KGUID: "guid", KDateTime: "datetime", KStruct: "struct", KArray: "array"}

var kindByName = map[string]Kind{"u8": KU8, "u16": KU16, "i16": KI16, "i32": KI32, "u32": KU32, "i64": KI64, "u64": KU64, "u64b": KU64B, "f32?": KF32,
	"bool": KBool, "string": KString, "blob": KBlob, "guid": KGUID, "datetime": KDateTime}

// TypeCode is the exe's descriptor type code of the kind.
func (k Kind) TypeCode() int {
	switch k {
	case KU8:
		return 0
	case KU16:
		return 1
	case KI16:
		return 2
	case KI32:
		return 3
	case KU32:
		return 4
	case KI64:
		return 5
	case KU64:
		return 6
	case KF32:
		return 7
	case KString:
		return 9
	case KStruct:
		return 0xC
	case KArray:
		return 0xE
	case KDateTime:
		return 0x10
	case KBool:
		return 0x11
	case KGUID:
		return 0x12
	case KU64B:
		return 0x13
	case KBlob:
		return 0x14
	}
	return -1
}

func (k Kind) String() string { return kindNames[k] }

// Field is one entry of a struct (or the element description of an array).
type Field struct {
	Name   string
	Kind   Kind
	Max    int      // string/blob: the size in bytes of the exe's fixed buffer (0 = unbounded)
	Fields []*Field // Struct: members
	Elem   *Field   // Array: element
}

// Spec renders the field back into the compact schema text (the inverse of ParseFields).
func (f *Field) Spec() string {
	var b strings.Builder
	f.spec(&b)
	return b.String()
}

func (f *Field) spec(b *strings.Builder) {
	b.WriteString(f.Name)
	t := f
	if f.Kind == KArray {
		b.WriteString("[]")
		t = f.Elem
	}
	if t.Kind == KStruct {
		b.WriteString("{")
		for i, c := range t.Fields {
			if i > 0 {
				b.WriteString(", ")
			}
			c.spec(b)
		}
		b.WriteString("}")
		return
	}
	b.WriteString(":" + t.Kind.String())
	if t.Max > 0 {
		b.WriteString("(" + strconv.Itoa(t.Max) + ")")
	}
}

// SpecOf renders a field list.
func SpecOf(fields []*Field) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f.Spec()
	}
	return strings.Join(parts, ", ")
}

// ParseFields parses the compact schema text used by the catalogue (docs/re/online-services-xls-catalogue.tsv):
//
//	name:type   name:string(32)   name:blob(6)   name[]:u64   name{a:u8, b:i32}   name[]{a:u8, ...}
//
// "-" or the empty string is an empty field list.
func ParseFields(spec string) ([]*Field, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == "-" {
		return nil, nil
	}
	p := &specParser{s: spec}
	fs, err := p.list(false)
	if err != nil {
		return nil, fmt.Errorf("schema %q: %w", cut(spec, 60), err)
	}
	if p.i < len(p.s) {
		return nil, fmt.Errorf("schema %q: trailing text at %d", cut(spec, 60), p.i)
	}
	return fs, nil
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

type specParser struct {
	s string
	i int
}

func (p *specParser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *specParser) skipSpace() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func isIdent(c byte) bool {
	return c == '_' || c == '?' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func (p *specParser) ident() string {
	st := p.i
	for p.i < len(p.s) && isIdent(p.s[p.i]) {
		p.i++
	}
	return p.s[st:p.i]
}

// list parses fields separated by ", " until the end or (when nested) the closing brace.
func (p *specParser) list(nested bool) ([]*Field, error) {
	var out []*Field
	for {
		p.skipSpace()
		if nested && p.peek() == '}' {
			return out, nil
		}
		f, err := p.field()
		if err != nil {
			return nil, err
		}
		out = append(out, f)
		p.skipSpace()
		switch p.peek() {
		case ',':
			p.i++
		case '}':
			if nested {
				return out, nil
			}
			return nil, fmt.Errorf("unexpected } at %d", p.i)
		case 0:
			if nested {
				return nil, fmt.Errorf("missing } at end")
			}
			return out, nil
		default:
			return nil, fmt.Errorf("unexpected %q at %d", p.peek(), p.i)
		}
	}
}

func (p *specParser) field() (*Field, error) {
	name := p.ident()
	array := false
	if strings.HasPrefix(p.s[p.i:], "[]") {
		array = true
		p.i += 2
	}
	var t *Field
	switch p.peek() {
	case '{':
		p.i++
		members, err := p.list(true)
		if err != nil {
			return nil, err
		}
		if p.peek() != '}' {
			return nil, fmt.Errorf("missing } for %q", name)
		}
		p.i++
		t = &Field{Name: name, Kind: KStruct, Fields: members}
	case ':':
		p.i++
		tn := p.ident()
		k, ok := kindByName[tn]
		if !ok {
			return nil, fmt.Errorf("field %q: unknown type %q", name, tn)
		}
		t = &Field{Name: name, Kind: k}
		if p.peek() == '(' {
			p.i++
			st := p.i
			for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
				p.i++
			}
			n, err := strconv.Atoi(p.s[st:p.i])
			if err != nil || p.peek() != ')' {
				return nil, fmt.Errorf("field %q: bad size", name)
			}
			p.i++
			t.Max = n
		}
	default:
		return nil, fmt.Errorf("field %q: expected : or { at %d", name, p.i)
	}
	if array {
		elem := *t
		elem.Name = ""
		return &Field{Name: name, Kind: KArray, Elem: &elem}, nil
	}
	return t, nil
}

// MustParse is ParseFields that panics (for built-in specs).
func MustParse(spec string) []*Field {
	fs, err := ParseFields(spec)
	if err != nil {
		panic(err)
	}
	return fs
}
