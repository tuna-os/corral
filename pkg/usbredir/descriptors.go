package usbredir

import (
	"encoding/binary"
	"errors"
)

// Types of endpoints, as in the last bits of their descriptor.
const (
	typeControl   = 0
	typeIso       = 1
	typeBulk      = 2
	typeInterrupt = 3
	typeNone      = 255
)

const classHub = 9

type endpoint struct {
	address, kind, interval uint8
	maxPacket               uint16 // as the descriptor has it
}

// packetSize is the most data in one packet, or in one microframe of a
// fast endpoint that sends up to three packets in each.
func (e endpoint) packetSize() int {
	return int(e.maxPacket&0x7ff) * (1 + int(e.maxPacket>>11&3))
}

type setting struct {
	number, alt               uint8
	class, subclass, protocol uint8
	endpoints                 []endpoint
}

type description struct {
	class, subclass, protocol uint8
	vendor, product, version  uint16
	configs                   map[uint8][]setting
}

// parseDescriptors reads what the kernel gives at the start of a device file:
// the device descriptor, and each configuration in full.
func parseDescriptors(raw []byte) (description, error) {
	const deviceSize = 18
	if len(raw) < deviceSize || raw[1] != 1 {
		return description{}, errors.New("this is not a USB device")
	}
	d := description{class: raw[4], subclass: raw[5], protocol: raw[6],
		vendor: binary.LittleEndian.Uint16(raw[8:]), product: binary.LittleEndian.Uint16(raw[10:]),
		version: binary.LittleEndian.Uint16(raw[12:]), configs: map[uint8][]setting{}}
	var config uint8
	var current *setting
	for rest := raw[deviceSize:]; len(rest) >= 2; {
		size := int(rest[0])
		if size < 2 || size > len(rest) {
			break // Broken descriptors are common. What came before is good.
		}
		b := rest[:size]
		rest = rest[size:]
		switch {
		case b[1] == 2 && size >= 9: // configuration
			config, current = b[5], nil
			d.configs[config] = nil
		case b[1] == 4 && size >= 9: // interface
			d.configs[config] = append(d.configs[config], setting{number: b[2], alt: b[3], class: b[5], subclass: b[6], protocol: b[7]})
			current = &d.configs[config][len(d.configs[config])-1]
		case b[1] == 5 && size >= 7 && current != nil: // endpoint
			current.endpoints = append(current.endpoints, endpoint{address: b[2], kind: b[3] & 3,
				maxPacket: binary.LittleEndian.Uint16(b[4:]), interval: b[6]})
		}
	}
	return d, nil
}

// interfaces lists the numbers of the interfaces of a configuration.
func (d description) interfaces(config uint8) []uint8 {
	var numbers []uint8
	for _, s := range d.configs[config] {
		if s.alt == 0 {
			numbers = append(numbers, s.number)
		}
	}
	return numbers
}

// active returns the setting of each interface that is in use. alts has the
// interfaces that are not at setting 0.
func (d description) active(config uint8, alts map[uint8]uint8) []setting {
	var all []setting
	for _, s := range d.configs[config] {
		if s.alt == alts[s.number] && len(all) < 32 {
			all = append(all, s)
		}
	}
	return all
}

// slot is the place of an endpoint in the lists of the protocol: 0 to 15 go
// to the device, 16 to 31 come from it.
func slot(address uint8) int { return int(address&0x80)>>3 | int(address&0x0f) }

type interfaceInfo struct {
	Count                             uint32
	Number, Class, Subclass, Protocol [32]uint8
}

type epInfo struct {
	Type, Interval, Interface [32]uint8
}

func infoOf(active []setting) (interfaceInfo, epInfo, [32]uint16) {
	var ii interfaceInfo
	var ep epInfo
	var sizes [32]uint16
	for i := range ep.Type {
		ep.Type[i] = typeNone
	}
	ep.Type[0], ep.Type[16] = typeControl, typeControl
	ii.Count = uint32(len(active))
	for i, s := range active {
		ii.Number[i], ii.Class[i], ii.Subclass[i], ii.Protocol[i] = s.number, s.class, s.subclass, s.protocol
		for _, e := range s.endpoints {
			n := slot(e.address)
			ep.Type[n], ep.Interval[n], ep.Interface[n], sizes[n] = e.kind, e.interval, s.number, e.maxPacket
		}
	}
	return ii, ep, sizes
}
