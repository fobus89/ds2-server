package system

import (
	"log"
	"time"

	"mmo/hub/component"
	"mmo/hub/net"
	"mmo/hub/world"
	"mmo/proto"

	"github.com/mlange-42/ark/ecs"
)

// Handoff отдаёт игрока соседнему хабу, когда он ушёл за свой кусок.
// Запас в Past нужен, чтобы стоящий на черте не прыгал туда-сюда.
type Handoff struct {
	W    *world.World
	N    *net.Net
	B    *Bounds // границы приходят от шлюза и меняются на ходу
	Past float32

	filter *ecs.Filter3[component.Position, component.Client, component.WorldObject]

	// Сущности удаляем после закрытия запроса: во время обхода
	// мир заблокирован, менять его состав нельзя.
	leaving []leaver
}

type leaver struct {
	entity   ecs.Entity
	objectID uint32
	target   uint8
	x, z     float32
	seq      uint32
}

func (s *Handoff) Init() {
	s.filter = ecs.NewFilter3[component.Position, component.Client, component.WorldObject](s.W.ECS)
}

func (s *Handoff) Update(_ time.Duration) {
	s.leaving = s.leaving[:0]

	q := s.filter.Query()
	for q.NextTable() {
		pos, cli, obj := q.GetColumns()
		cli = cli[:len(pos)]
		obj = obj[:len(pos)]
		for i := range pos {
			if obj[i].Ghost {
				continue
			}
			x, z := pos[i].X, pos[i].Z
			if !s.B.Outside(x, z, s.Past) {
				continue
			}
			// Кому отдать — решает шлюз: он один знает, где сейчас
			// проходят черты и какие хабы живы. Мы только говорим,
			// что игрок больше не наш.
			target := s.B.Hub
			s.leaving = append(s.leaving, leaver{
				entity: obj[i].Entity, objectID: obj[i].ObjectID,
				target: target, x: x, z: z, seq: cli[i].Seq,
			})
		}
	}

	for _, l := range s.leaving {
		b := proto.Buf{B: s.N.Buf()[:0]}
		b.U8(proto.GHandoff)
		b.U32(l.objectID)
		b.U8(l.target)
		b.F32(l.x)
		b.F32(l.z)
		b.U32(l.seq)
		s.N.Send(0, b.B)

		log.Printf("хаб %d: игрок %d вышел за кусок (%.0f, %.0f), отдаю шлюзу", s.B.Hub, l.objectID, l.x, l.z)
		s.W.Drop(l.objectID, l.entity)
	}
}
