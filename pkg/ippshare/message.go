package ippshare

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
)

// Tags of RFC 8010 that this package looks at.
const (
	groupOperation = 0x01
	groupJob       = 0x02
	groupEnd       = 0x03
	groupPrinter   = 0x04
	groupDocument  = 0x09
	lastGroup      = 0x0f // above are values

	tagInteger         = 0x21
	tagEnum            = 0x23
	tagBeginCollection = 0x34
	tagEndCollection   = 0x37
	tagName            = 0x42
	tagKeyword         = 0x44
	tagURI             = 0x45
	tagCharset         = 0x47
	tagLanguage        = 0x48
	tagMemberName      = 0x4a
	tagExtension       = 0x7f
)

var errMessage = errors.New("not an IPP message")

// value is one value of an attribute. Members of a collection are values of the
// attribute that has the collection, as they are on the wire.
type value struct {
	tag  byte
	data []byte
}

type attribute struct {
	name   string
	values []value
}

type group struct {
	tag   byte
	attrs []attribute
}

// message is an IPP request or response, without the document that can follow.
type message struct {
	version [2]byte
	code    uint16 // the operation, or the status
	id      uint32
	groups  []group
}

// readMessage reads up to the end of the attributes, and no byte of the
// document.
//
// This package judges an attribute by its name, so it refuses what CUPS would
// read as another name or another end of the attributes: a NUL byte in a name,
// the extension tag, after which CUPS reads the real tag from 4 more bytes, and
// collections that are not whole.
func readMessage(in *bufio.Reader, limit int) (*message, error) {
	left := limit
	read := func(n int) ([]byte, error) {
		if left -= n; left < 0 {
			return nil, errMessage
		}
		b := make([]byte, n)
		_, err := io.ReadFull(in, b)
		return b, err
	}
	field := func() ([]byte, error) {
		n, err := read(2)
		if err != nil {
			return nil, err
		}
		return read(int(binary.BigEndian.Uint16(n)))
	}
	head, err := read(8)
	if err != nil {
		return nil, err
	}
	m := &message{version: [2]byte{head[0], head[1]}, code: binary.BigEndian.Uint16(head[2:]), id: binary.BigEndian.Uint32(head[4:])}
	depth := 0 // of collections
	for {
		tag, err := read(1)
		if err != nil {
			return nil, err
		}
		if tag[0] == tagExtension {
			return nil, errMessage
		}
		if tag[0] <= lastGroup && depth > 0 {
			return nil, errMessage
		}
		if tag[0] == groupEnd {
			return m, nil
		}
		if tag[0] <= lastGroup {
			m.groups = append(m.groups, group{tag: tag[0]})
			continue
		}
		name, err := field()
		if err != nil {
			return nil, err
		}
		data, err := field()
		if err != nil {
			return nil, err
		}
		if len(m.groups) == 0 || bytes.IndexByte(name, 0) >= 0 || len(name) > 0 && depth > 0 {
			return nil, errMessage
		}
		switch tag[0] {
		case tagBeginCollection:
			depth++
		case tagEndCollection, tagMemberName:
			if depth == 0 {
				return nil, errMessage
			}
			if tag[0] == tagEndCollection {
				depth--
			}
		}
		g := &m.groups[len(m.groups)-1]
		if len(name) > 0 {
			g.attrs = append(g.attrs, attribute{name: string(name)})
		} else if len(g.attrs) == 0 {
			return nil, errMessage
		}
		a := &g.attrs[len(g.attrs)-1]
		a.values = append(a.values, value{tag[0], data})
	}
}

func (m *message) bytes() []byte {
	b := []byte{m.version[0], m.version[1]}
	b = binary.BigEndian.AppendUint16(b, m.code)
	b = binary.BigEndian.AppendUint32(b, m.id)
	field := func(s []byte) {
		b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
		b = append(b, s...)
	}
	for _, g := range m.groups {
		b = append(b, g.tag)
		for _, a := range g.attrs {
			for i, v := range a.values {
				b = append(b, v.tag)
				if i == 0 {
					field([]byte(a.name))
				} else {
					field(nil)
				}
				field(v.data)
			}
		}
	}
	return append(b, groupEnd)
}

// find returns the first attribute of a name.
func (g *group) find(name string) *attribute {
	i := slices.IndexFunc(g.attrs, func(a attribute) bool { return a.name == name })
	if i < 0 {
		return nil
	}
	return &g.attrs[i]
}

// integer is the value of an attribute with one integer.
func (g *group) integer(name string) (uint32, bool) {
	a := g.find(name)
	if a == nil || len(a.values) != 1 || a.values[0].tag != tagInteger || len(a.values[0].data) != 4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(a.values[0].data), true
}

func text(tag byte, name, s string) attribute {
	return attribute{name, []value{{tag, []byte(s)}}}
}

func integer(name string, n uint32) attribute {
	return attribute{name, []value{{tagInteger, binary.BigEndian.AppendUint32(nil, n)}}}
}
