// Package orderedjson is the JSON value the dsh fixtures are written in: object
// members keep the order they were decoded or set in, and the encoders emit the
// layout the fixtures were committed in.
//
// Order is content here, not presentation. The fixture manager publishes
// `pnpm-lock.yaml` as the indented bytes of its graph, and the graph's member
// order is part of those bytes: a rename is Python's `d[new] = d.pop(old)`, which
// moves a key to the end, and a key that is set again keeps its position. The
// encoders therefore have to reproduce Python's layout exactly for the bytes to
// be the same bytes.
//
// Numbers are integers. No fixture carries a fraction or an exponent, and
// reproducing Python's float repr is not worth owning, so a float is a decode
// error rather than something silently rounded.
package orderedjson

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Object is a JSON object whose members are ordered.
type Object struct {
	Members []Member
}

// Member is one key and its value.
type Member struct {
	Key   string
	Value Value
}

// Value is any JSON value: Object, []Value, string, int64, bool, or nil.
type Value any

// New returns an empty object.
func New() *Object { return &Object{} }

// Len is the number of members.
func (o *Object) Len() int { return len(o.Members) }

// Keys are the member names in order.
func (o *Object) Keys() []string {
	keys := make([]string, 0, len(o.Members))
	for _, member := range o.Members {
		keys = append(keys, member.Key)
	}
	return keys
}

// Index is the position of a key, or -1.
func (o *Object) Index(key string) int {
	for index, member := range o.Members {
		if member.Key == key {
			return index
		}
	}
	return -1
}

// Get returns one member's value.
func (o *Object) Get(key string) (Value, bool) {
	if index := o.Index(key); index >= 0 {
		return o.Members[index].Value, true
	}
	return nil, false
}

// Set writes one member, keeping an existing key's position and appending a new
// one, as assigning to a Python dict does.
func (o *Object) Set(key string, value Value) {
	if index := o.Index(key); index >= 0 {
		o.Members[index].Value = value
		return
	}
	o.Members = append(o.Members, Member{Key: key, Value: value})
}

// Pop removes one member and returns its value: `dict.pop`.
func (o *Object) Pop(key string) (Value, bool) {
	index := o.Index(key)
	if index < 0 {
		return nil, false
	}
	value := o.Members[index].Value
	o.Members = append(o.Members[:index], o.Members[index+1:]...)
	return value, true
}

// Delete removes one member if it is there: `del d[key]` after a membership test.
func (o *Object) Delete(key string) bool {
	_, found := o.Pop(key)
	return found
}

// Rename is `d[to] = d.pop(from)`: the key moves to the end of the object, which
// is what makes a renamed graph key's bytes differ from an edited one's.
func (o *Object) Rename(from, to string) error {
	value, found := o.Pop(from)
	if !found {
		return fmt.Errorf("cannot rename %q: no such member", from)
	}
	o.Set(to, value)
	return nil
}

// ObjectValue is the value as an object, or a failed type assertion named for
// the caller.
func ObjectValue(value Value, where string) (*Object, error) {
	object, isObject := value.(*Object)
	if !isObject {
		return nil, fmt.Errorf("%s is %s, not an object", where, Kind(value))
	}
	return object, nil
}

// ArrayValue is the value as an array.
func ArrayValue(value Value, where string) ([]Value, error) {
	array, isArray := value.([]Value)
	if !isArray {
		return nil, fmt.Errorf("%s is %s, not an array", where, Kind(value))
	}
	return array, nil
}

// Kind names a value's type, for a diagnostic.
func Kind(value Value) string {
	switch value.(type) {
	case nil:
		return "null"
	case *Object:
		return "an object"
	case []Value:
		return "an array"
	case string:
		return "a string"
	case int64:
		return "an integer"
	case bool:
		return "a boolean"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// Decode parses one JSON value. A duplicate key replaces the earlier value in
// place, as `json.loads` does.
func Decode(body []byte) (Value, error) {
	parser := &parser{body: body}
	value, err := parser.value()
	if err != nil {
		return nil, err
	}
	parser.space()
	if parser.at < len(parser.body) {
		return nil, parser.fail("trailing bytes after the value")
	}
	return value, nil
}

type parser struct {
	body []byte
	at   int
}

func (p *parser) fail(what string) error {
	return fmt.Errorf("%s at byte %d", what, p.at)
}

func (p *parser) space() {
	for p.at < len(p.body) {
		switch p.body[p.at] {
		case ' ', '\t', '\n', '\r':
			p.at++
		default:
			return
		}
	}
}

func (p *parser) value() (Value, error) {
	p.space()
	if p.at >= len(p.body) {
		return nil, p.fail("unexpected end of input")
	}
	switch p.body[p.at] {
	case '{':
		return p.object()
	case '[':
		return p.array()
	case '"':
		return p.text()
	case 't':
		return p.literal("true", true)
	case 'f':
		return p.literal("false", false)
	case 'n':
		return p.literal("null", nil)
	default:
		return p.number()
	}
}

func (p *parser) literal(word string, value Value) (Value, error) {
	if !strings.HasPrefix(string(p.body[p.at:]), word) {
		return nil, p.fail("not the literal " + word)
	}
	p.at += len(word)
	return value, nil
}

func (p *parser) object() (Value, error) {
	p.at++ // {
	object := New()
	p.space()
	if p.at < len(p.body) && p.body[p.at] == '}' {
		p.at++
		return object, nil
	}
	for {
		p.space()
		if p.at >= len(p.body) || p.body[p.at] != '"' {
			return nil, p.fail("an object member must start with a string key")
		}
		key, err := p.text()
		if err != nil {
			return nil, err
		}
		p.space()
		if p.at >= len(p.body) || p.body[p.at] != ':' {
			return nil, p.fail("a member key must be followed by a colon")
		}
		p.at++
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		object.Set(key.(string), value)
		p.space()
		if p.at >= len(p.body) {
			return nil, p.fail("an object ended without a closing brace")
		}
		switch p.body[p.at] {
		case ',':
			p.at++
		case '}':
			p.at++
			return object, nil
		default:
			return nil, p.fail("expected a comma or a closing brace")
		}
	}
}

func (p *parser) array() (Value, error) {
	p.at++ // [
	array := []Value{}
	p.space()
	if p.at < len(p.body) && p.body[p.at] == ']' {
		p.at++
		return array, nil
	}
	for {
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		array = append(array, value)
		p.space()
		if p.at >= len(p.body) {
			return nil, p.fail("an array ended without a closing bracket")
		}
		switch p.body[p.at] {
		case ',':
			p.at++
		case ']':
			p.at++
			return array, nil
		default:
			return nil, p.fail("expected a comma or a closing bracket")
		}
	}
}

func (p *parser) text() (Value, error) {
	p.at++ // "
	var builder strings.Builder
	for p.at < len(p.body) {
		character := p.body[p.at]
		switch {
		case character == '"':
			p.at++
			return builder.String(), nil
		case character == '\\':
			p.at++
			if p.at >= len(p.body) {
				return nil, p.fail("a string ended inside an escape")
			}
			escaped := p.body[p.at]
			p.at++
			switch escaped {
			case '"', '\\', '/':
				builder.WriteByte(escaped)
			case 'b':
				builder.WriteByte('\b')
			case 'f':
				builder.WriteByte('\f')
			case 'n':
				builder.WriteByte('\n')
			case 'r':
				builder.WriteByte('\r')
			case 't':
				builder.WriteByte('\t')
			case 'u':
				first, err := p.hex4()
				if err != nil {
					return nil, err
				}
				if utf16.IsSurrogate(first) {
					if p.at+1 >= len(p.body) || p.body[p.at] != '\\' || p.body[p.at+1] != 'u' {
						return nil, p.fail("a high surrogate without its pair")
					}
					p.at += 2
					second, err := p.hex4()
					if err != nil {
						return nil, err
					}
					builder.WriteRune(utf16.DecodeRune(first, second))
				} else {
					builder.WriteRune(first)
				}
			default:
				return nil, p.fail("unknown escape \\" + string(escaped))
			}
		case character < 0x20:
			return nil, p.fail("a raw control character in a string")
		default:
			builder.WriteByte(character)
			p.at++
		}
	}
	return nil, p.fail("a string ended without a closing quote")
}

func (p *parser) hex4() (rune, error) {
	if p.at+4 > len(p.body) {
		return 0, p.fail("a \\u escape needs four hex digits")
	}
	value, err := strconv.ParseUint(string(p.body[p.at:p.at+4]), 16, 32)
	if err != nil {
		return 0, p.fail("a \\u escape needs four hex digits")
	}
	p.at += 4
	return rune(value), nil
}

// number parses an integer. A fraction or an exponent is refused: the fixtures
// carry none, and Python's float repr is not a thing this package can promise.
func (p *parser) number() (Value, error) {
	start := p.at
	if p.at < len(p.body) && (p.body[p.at] == '-' || p.body[p.at] == '+') {
		p.at++
	}
	digits := p.at
	for p.at < len(p.body) && p.body[p.at] >= '0' && p.body[p.at] <= '9' {
		p.at++
	}
	if p.at == digits {
		return nil, p.fail("not a number")
	}
	if p.at < len(p.body) && (p.body[p.at] == '.' || p.body[p.at] == 'e' || p.body[p.at] == 'E') {
		return nil, p.fail("a fraction or an exponent is not an integer, and the fixtures carry none")
	}
	value, err := strconv.ParseInt(string(p.body[start:p.at]), 10, 64)
	if err != nil {
		return nil, p.fail("an integer out of range")
	}
	return value, nil
}

// Indent2 is `json.dumps(value, indent=2)`: a member per line, `",\n"` between
// members, `": "` after a key, and `{}`/`[]` for the empty containers.
func Indent2(value Value) []byte {
	builder := &strings.Builder{}
	writeIndented(builder, value, 0)
	return []byte(builder.String())
}

func writeIndented(builder *strings.Builder, value Value, depth int) {
	indent := strings.Repeat("  ", depth)
	inner := strings.Repeat("  ", depth+1)
	switch typed := value.(type) {
	case *Object:
		if typed.Len() == 0 {
			builder.WriteString("{}")
			return
		}
		builder.WriteString("{\n")
		for index, member := range typed.Members {
			builder.WriteString(inner)
			writeString(builder, member.Key)
			builder.WriteString(": ")
			writeIndented(builder, member.Value, depth+1)
			if index != len(typed.Members)-1 {
				builder.WriteString(",")
			}
			builder.WriteString("\n")
		}
		builder.WriteString(indent + "}")
	case []Value:
		if len(typed) == 0 {
			builder.WriteString("[]")
			return
		}
		builder.WriteString("[\n")
		for index, item := range typed {
			builder.WriteString(inner)
			writeIndented(builder, item, depth+1)
			if index != len(typed)-1 {
				builder.WriteString(",")
			}
			builder.WriteString("\n")
		}
		builder.WriteString(indent + "]")
	default:
		writeScalar(builder, value)
	}
}

// Compact is `json.dumps(value)`: `", "` and `": "` between the parts.
func Compact(value Value) []byte {
	builder := &strings.Builder{}
	writeCompact(builder, value)
	return []byte(builder.String())
}

func writeCompact(builder *strings.Builder, value Value) {
	switch typed := value.(type) {
	case *Object:
		builder.WriteString("{")
		for index, member := range typed.Members {
			if index > 0 {
				builder.WriteString(", ")
			}
			writeString(builder, member.Key)
			builder.WriteString(": ")
			writeCompact(builder, member.Value)
		}
		builder.WriteString("}")
	case []Value:
		builder.WriteString("[")
		for index, item := range typed {
			if index > 0 {
				builder.WriteString(", ")
			}
			writeCompact(builder, item)
		}
		builder.WriteString("]")
	default:
		writeScalar(builder, value)
	}
}

func writeScalar(builder *strings.Builder, value Value) {
	switch typed := value.(type) {
	case nil:
		builder.WriteString("null")
	case bool:
		if typed {
			builder.WriteString("true")
		} else {
			builder.WriteString("false")
		}
	case int64:
		builder.WriteString(strconv.FormatInt(typed, 10))
	case string:
		writeString(builder, typed)
	default:
		panic("orderedjson: " + Kind(value) + " is not a JSON value")
	}
}

// writeString escapes as Python's `json.dumps(ensure_ascii=True)` does: the two
// quotes, the short forms for the five named controls, `\u00xx` for the rest,
// and every non-ASCII rune as a `\u` escape (a surrogate pair above U+FFFF).
// `/`, `<`, `>` and `&` are not escaped.
func writeString(builder *strings.Builder, text string) {
	builder.WriteByte('"')
	for _, character := range text {
		switch character {
		case '"':
			builder.WriteString(`\"`)
		case '\\':
			builder.WriteString(`\\`)
		case '\b':
			builder.WriteString(`\b`)
		case '\f':
			builder.WriteString(`\f`)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		default:
			switch {
			case character >= 0x20 && character <= 0x7e:
				builder.WriteRune(character)
			case character <= 0xffff:
				writeEscape(builder, uint16(character))
			default:
				high, low := utf16.EncodeRune(character)
				writeEscape(builder, uint16(high))
				writeEscape(builder, uint16(low))
			}
		}
	}
	builder.WriteByte('"')
}

func writeEscape(builder *strings.Builder, unit uint16) {
	const hex = "0123456789abcdef"
	builder.WriteString(`\u`)
	builder.WriteByte(hex[unit>>12&0xf])
	builder.WriteByte(hex[unit>>8&0xf])
	builder.WriteByte(hex[unit>>4&0xf])
	builder.WriteByte(hex[unit&0xf])
}
