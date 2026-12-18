// Команды: разбирают пакет от шлюза и записывают намерение в компоненты.
// Никакой логики здесь нет, её делают системы.
package command

import (
	"mmo/proto"
)

type Handler func(r *proto.Rd)

type Command struct {
	Opcode uint8
	Handle Handler
}

// Set — всё, что умеет отдать свои команды.
type Set interface {
	Commands() []Command
}

type Dispatcher struct {
	handlers [256]Handler
}

func New(sets ...Set) *Dispatcher {
	d := &Dispatcher{}
	for _, s := range sets {
		for _, c := range s.Commands() {
			d.handlers[c.Opcode] = c.Handle
		}
	}
	return d
}

func (d *Dispatcher) Dispatch(msg []byte) {
	r := &proto.Rd{B: msg}
	if h := d.handlers[r.U8()]; h != nil {
		h(r)
	}
}
