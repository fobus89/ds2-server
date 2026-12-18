package system

import (
	"time"

	"mmo/hub/component"
	"mmo/hub/net"
	"mmo/hub/world"
	"mmo/proto"

	"github.com/mlange-42/ark/ecs"
)

// Border отдаёт соседним хабам тех, кто стоит у края,
// чтобы по ту сторону границы их было видно.
type Border struct {
	W     *world.World
	N     *net.Net
	B     *Bounds
	Strip float32

	filter *ecs.Filter3[component.Position, component.Movement, component.WorldObject]
	strip  []proto.EntityV
}

func (s *Border) Init() {
	s.filter = ecs.NewFilter3[component.Position, component.Movement, component.WorldObject](s.W.ECS)
}

// Сколько призраков влезает в одну датаграмму:
// заголовок [3][hub][more][count u16] — 5 байт.
const borderChunk = (proto.MaxPacket - 5) / proto.EntityVSize

func (s *Border) Update(_ time.Duration) {
	s.strip = s.strip[:0]

	q := s.filter.Query()
	for q.NextTable() {
		pos, mov, obj := q.GetColumns()
		mov = mov[:len(pos)]
		obj = obj[:len(pos)]
		for i := range pos {
			if obj[i].Ghost {
				continue
			}
			x, z := pos[i].X, pos[i].Z
			if s.B.NearEdge(x, z, s.Strip) {
				s.strip = append(s.strip, proto.EntityV{
					ID: obj[i].ObjectID, X: x, Z: z, Version: mov[i].Version,
				})
			}
		}
	}

	// Шлём кусками. Пустую полосу тоже шлём, одним пустым куском:
	// иначе сосед не узнает, что всех призраков пора убрать.
	for at := 0; ; at += borderChunk {
		end := at + borderChunk
		if end > len(s.strip) {
			end = len(s.strip)
		}
		more := uint8(0)
		if end < len(s.strip) {
			more = 1
		}

		b := proto.Buf{B: s.N.Buf()[:0], Max: proto.MaxPacket}
		b.U8(proto.GBorder)
		b.U8(s.B.Hub)
		b.U8(more)
		b.U16(uint16(end - at))
		for _, e := range s.strip[at:end] {
			b.EntityV(e)
		}
		if b.Over || !s.N.Send(0, b.B) {
			s.N.Release(b.B)
		}

		if more == 0 {
			return
		}
	}
}
