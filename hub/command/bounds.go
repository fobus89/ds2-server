package command

import (
	"log"

	"mmo/hub/system"
	"mmo/proto"
)

// Bounds — команда «теперь твой кусок карты такой».
// Шлюз шлёт её при каждой перестройке: он один знает, сколько хабов
// живо и где проходят черты.
type Bounds struct {
	b *system.Bounds
}

func NewBounds(b *system.Bounds) *Bounds { return &Bounds{b: b} }

func (c *Bounds) Commands() []Command {
	return []Command{{Opcode: proto.HBounds, Handle: c.set}}
}

func (c *Bounds) set(r *proto.Rd) {
	hub := r.U8()
	minX, maxX := r.F32(), r.F32()
	minZ, maxZ := r.F32(), r.F32()
	if r.Err || minX >= maxX || minZ >= maxZ {
		return
	}
	if c.b.Hub == hub && c.b.MinX == minX && c.b.MaxX == maxX &&
		c.b.MinZ == minZ && c.b.MaxZ == maxZ {
		return // ничего не поменялось, молчим
	}
	c.b.Hub = hub
	c.b.MinX, c.b.MaxX, c.b.MinZ, c.b.MaxZ = minX, maxX, minZ, maxZ
	log.Printf("хаб %d: новый кусок x=[%.0f..%.0f] z=[%.0f..%.0f]", hub, minX, maxX, minZ, maxZ)
}
