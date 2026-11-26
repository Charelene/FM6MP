package lsp

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"fm6mp/encore/xtsw"
)

// Call is one Xls web-service method with its request and response schemas.
type Call struct {
	Service string // e.g. "Forza.WebServices.User" (the X-ClassName before the comma)
	Method  string // e.g. "Logon"
	Params  []*xtsw.Field
	Results []*xtsw.Field
}

// Name is "User.Logon".
func (c *Call) Name() string { return CallName(c.Service, c.Method) }

// Catalogue maps (service, method) to schemas.
type Catalogue struct {
	calls map[[2]string]*Call
}

// NewCatalogue makes an empty catalogue.
func NewCatalogue() *Catalogue { return &Catalogue{calls: map[[2]string]*Call{}} }

// Add registers a call from schema texts in either grammar NormalizeSpec accepts ("-" or "" = no fields). A call added again replaces the
// earlier entry.
func (c *Catalogue) Add(service, method, params, results string) error {
	p, err := xtsw.ParseFields(NormalizeSpec(params))
	if err != nil {
		return fmt.Errorf("%s.%s parameters: %w", service, method, err)
	}
	r, err := xtsw.ParseFields(NormalizeSpec(results))
	if err != nil {
		return fmt.Errorf("%s.%s results: %w", service, method, err)
	}
	c.calls[[2]string{BaseClass(service), method}] = &Call{Service: BaseClass(service), Method: method, Params: p, Results: r}
	return nil
}

// MustAdd is Add that panics (for built-in schemas).
func (c *Catalogue) MustAdd(service, method, params, results string) {
	if err := c.Add(service, method, params, results); err != nil {
		panic(err)
	}
}

// Has reports whether the call is known.
func (c *Catalogue) Has(service, method string) bool {
	return c.calls[[2]string{BaseClass(service), method}] != nil
}

// Lookup finds a call by X-ClassName (with or without the ", Assembly" part) and X-Method.
func (c *Catalogue) Lookup(class, method string) *Call {
	return c.calls[[2]string{BaseClass(class), method}]
}

// Len is the number of calls.
func (c *Catalogue) Len() int { return len(c.calls) }

// BaseClass strips the assembly part: "Forza.WebServices.User, Forza.WebServices" -> "Forza.WebServices.User".
func BaseClass(class string) string {
	base, _, _ := strings.Cut(class, ",")
	return strings.TrimSpace(base)
}

// CallName is "User.Logon" for a class and method.
func CallName(class, method string) string {
	cls := BaseClass(class)
	if i := strings.LastIndex(cls, "."); i >= 0 {
		cls = cls[i+1:]
	}
	if cls == "" {
		return method
	}
	return cls + "." + method
}

// NormalizeSpec turns the descriptor-dump grammar of the FM6 schema table (docs/re/online-services-xls-schemas.tsv on the research
// machine: "a:u8,list[u64],objs[{x:i32}]") into the grammar of xtsw.ParseFields ("a:u8, list[]:u64, objs[]{x:i32}"). Text already in the
// xtsw grammar passes unchanged.
func NormalizeSpec(spec string) string {
	s := strings.TrimSpace(spec)
	var b strings.Builder
	var closers []bool // per open '{': whether a ']' follows its '}' (an array of structs in the dump grammar)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '[' && i+1 < len(s) && s[i+1] == ']':
			b.WriteString("[]")
			i++
		case ch == '[' && i+1 < len(s) && s[i+1] == '{':
			b.WriteString("[]{")
			closers = append(closers, true)
			i++
		case ch == '[':
			// name[type] or name[type(n)]
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				b.WriteString(s[i:])
				return b.String()
			}
			b.WriteString("[]:" + s[i+1:i+end])
			i += end
		case ch == '{':
			b.WriteByte('{')
			closers = append(closers, false)
		case ch == '}':
			b.WriteByte('}')
			if n := len(closers); n > 0 {
				if closers[n-1] && i+1 < len(s) && s[i+1] == ']' {
					i++
				}
				closers = closers[:n-1]
			}
		case ch == ',':
			b.WriteString(", ")
			for i+1 < len(s) && s[i+1] == ' ' {
				i++
			}
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

// Prefix maps the start of a descriptor name in the schema table to the service class it belongs to (e.g. "ForzaUser" ->
// "Forza.WebServices.User"). A title gives its list longest prefix first.
type Prefix struct {
	Name    string
	Service string
}

// LoadSchemaTable reads a descriptor table with the columns call, kind, entry_rva, has_wrapper, full_schema (rows named
// <Prefix><Method>_Parameters / _Results) and adds every call whose name a prefix resolves. A call that has only one side gets "-" for the
// other. Calls already in the catalogue are replaced, so load the table before adding built-ins that must win. Rows that do not resolve
// or parse are returned in skipped.
func (c *Catalogue) LoadSchemaTable(path string, prefixes []Prefix) (added int, skipped []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	type sides struct{ params, results string }
	calls := map[[2]string]*sides{}
	var order [][2]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		cols := strings.Split(strings.TrimRight(sc.Text(), "\r"), "\t")
		if len(cols) < 5 || cols[0] == "call" {
			continue
		}
		name, kind := cols[0], cols[1]
		stem := strings.TrimSuffix(strings.TrimSuffix(name, "_Parameters"), "_Results")
		service, method := "", ""
		for _, p := range prefixes {
			if strings.HasPrefix(stem, p.Name) && len(stem) > len(p.Name) {
				service, method = p.Service, stem[len(p.Name):]
				break
			}
		}
		if service == "" {
			skipped = append(skipped, name+": no service prefix")
			continue
		}
		key := [2]string{service, method}
		sd := calls[key]
		if sd == nil {
			sd = &sides{params: "-", results: "-"}
			calls[key] = sd
			order = append(order, key)
		}
		switch kind {
		case "Parameters":
			sd.params = cols[4]
		case "Results":
			sd.results = cols[4]
		default:
			skipped = append(skipped, name+": kind "+kind)
		}
	}
	if err := sc.Err(); err != nil {
		return added, skipped, err
	}
	for _, k := range order {
		sd := calls[k]
		if err := c.Add(k[0], k[1], sd.params, sd.results); err != nil {
			skipped = append(skipped, err.Error())
			continue
		}
		added++
	}
	return added, skipped, nil
}
