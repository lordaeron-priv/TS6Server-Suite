package query

import (
	"strconv"
	"strings"
)

// Command = ein Query-Kommando (Name + Parameter + Flags + Raw-Anhang).
type Command struct {
	Name   string
	Params [][2]string
	Flags  []string
	RawStr string // unescapter Anhang (z.B. Snapshot-Daten)
}

// P haengt ein key=value-Paar an (escaped).
func (c *Command) P(k, v string) *Command {
	c.Params = append(c.Params, [2]string{k, v})
	return c
}

// F haengt ein -flag an.
func (c *Command) F(f string) *Command {
	c.Flags = append(c.Flags, f)
	return c
}

// Raw setzt einen unescapten Parameter-String (bereits Server-Format).
func (c *Command) Raw(s string) *Command {
	c.RawStr = s
	return c
}

// Raw baut ein Kommando aus einer fertigen Zeile.
func Raw(line string) *Command { return &Command{RawStr: line} }

// String rendert die Kommandozeile (escaped).
func (c *Command) String() string {
	if c.Name == "" && c.RawStr != "" {
		return c.RawStr
	}
	var b strings.Builder
	b.WriteString(c.Name)
	for _, p := range c.Params {
		b.WriteByte(' ')
		b.WriteString(p[0])
		b.WriteByte('=')
		b.WriteString(escape(p[1]))
	}
	for _, f := range c.Flags {
		b.WriteByte(' ')
		b.WriteString(f)
	}
	if c.RawStr != "" {
		b.WriteByte(' ')
		b.WriteString(c.RawStr)
	}
	return b.String()
}

// escape codiert den Query-Escaping-Satz (TS3/TS6-Query).
func escape(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`, `/`, `\/`, ` `, `\s`, `|`, `\p`,
		"\n", `\n`, "\r", `\r`, "\t", `\t`, "\a", `\a`, "\b", `\b`,
		"\f", `\f`, "\v", `\v`,
	)
	return r.Replace(s)
}

// unescape dekodiert Server-Antworten.
func unescape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 's':
				b.WriteByte(' ')
			case 'p':
				b.WriteByte('|')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'a':
				b.WriteByte('\a')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'v':
				b.WriteByte('\v')
			case '/':
				b.WriteByte('/')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte(s[i+1])
			}
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// parseRow zerlegt EIN Row-Segment "k=v k=v" (keine |-Listen — die
// teilt parseRows vorher auf).
func parseRow(seg string) map[string]string {
	m := make(map[string]string, 8)
	for _, kv := range strings.Fields(seg) {
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			m[unescape(kv)] = ""
			continue
		}
		m[unescape(kv[:eq])] = unescape(kv[eq+1:])
	}
	return m
}

// parseRows zerlegt eine Zeile mit |-Listen in N Row-Maps.
func parseRows(line string) []map[string]string {
	var out []map[string]string
	for _, part := range strings.Split(line, "|") {
		out = append(out, parseRow(part))
	}
	return out
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
