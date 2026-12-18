package system

import (
	"sort"
	"time"

	"mmo/hub/component"
	"mmo/hub/grid"
	"mmo/hub/net"
	"mmo/hub/world"
	"mmo/proto"

	"github.com/mlange-42/ark/ecs"
)

const (
	MaxVisible = 100 // больше соседей за тик одному игроку не шлём

	ringNear  = 0.35 // доли радиуса обзора
	ringMid   = 0.7
	periodMid = 2 // средние — каждый второй тик
	periodFar = 4 // дальние — каждый четвёртый

	StaleTicks = 30 // дольше молчать нельзя: пакет мог потеряться
)

type cand struct {
	key     uint32
	e       proto.Entity
	version uint32
	d2      float32
	stale   uint32
}

// Snapshot собирает каждому игроку дельту: только изменившееся
// и список пропавших.
//
// Соседей берём из грида, а там в записи уже лежит всё нужное.
// Поэтому за чужими компонентами мы не ходим ни разу: сначала идём
// по колонкам своей таблицы, потом по памяти клеток.
type Snapshot struct {
	W     *world.World
	N     *net.Net
	Rings int

	filter *ecs.Filter5[component.Position, component.Movement,
		component.WorldObject, component.Client, component.Known]

	cands []cand
	gone  []component.GoneEntry
	ids   []uint32

	Packets, Skipped, Entities, Clipped, Overflow int
}

func (s *Snapshot) Init() {
	s.filter = ecs.NewFilter5[component.Position, component.Movement,
		component.WorldObject, component.Client, component.Known](s.W.ECS)
}

func (s *Snapshot) Update(_ time.Duration) {
	tick := s.W.Tick

	q := s.filter.Query()
	for q.NextTable() {
		pos, mov, obj, cli, known := q.GetColumns()
		mov = mov[:len(pos)]
		obj = obj[:len(pos)]
		cli = cli[:len(pos)]
		known = known[:len(pos)]

		for i := range pos {
			if obj[i].Ghost {
				continue // призракам снапшоты не шлём, они не наши клиенты
			}
			s.one(tick, &pos[i], &mov[i], &obj[i], &cli[i], &known[i])
		}
	}
}

func (s *Snapshot) one(tick uint32, pos *component.Position, mov *component.Movement,
	obj *component.WorldObject, cli *component.Client, known *component.Known) {

	s.cands = s.cands[:0]
	px, pz := pos.X, pos.Z
	selfID := obj.ObjectID
	selfKey := obj.Entity.ID()

	s.W.Grid.Around(px, pz, s.Rings, func(e *grid.Entry) {
		if e.Entity.ID() == selfKey {
			return // это мы сами
		}
		dx, dz := px-e.X, pz-e.Z
		d2 := dx*dx + dz*dz
		if d2 > ViewRange*ViewRange {
			return
		}
		key := e.Entity.ID()
		known.Touch(key, tick) // виден, даже если промолчим
		s.consider(tick, known, e, key, d2)
	})

	// Кого знали, но в этом тике не видели — сказать, что пропал.
	// Забывать их пока нельзя: вдруг пакет не уйдёт.
	s.gone = known.Gone(tick, s.gone[:0])
	s.ids = s.ids[:0]
	for _, g := range s.gone {
		s.ids = append(s.ids, g.ObjectID)
	}

	// Пакет обязан влезть в датаграмму. Заголовок + своя сущность, дальше
	// сначала место под пропавших (о них важнее сказать), остальное соседям.
	// Что не влезло, уйдёт следующим тиком: пометки мы им не ставим,
	// а пропавших пересчитывает Gone.
	const head = 1 + 4 + 4 + 4 + 2 + 2 + proto.EntitySize
	room := proto.MaxPacket - head
	if maxIDs := room / 4 / 4; len(s.ids) > maxIDs {
		s.ids = s.ids[:maxIDs] // пропавшим не больше четверти пакета
	}
	maxCands := (room - 4*len(s.ids)) / proto.EntitySize
	if maxCands > MaxVisible {
		maxCands = MaxVisible
	}
	if len(s.cands) > maxCands {
		sortCands(s.cands)
		s.cands = s.cands[:maxCands]
		s.Clipped++
	}

	// Сказать нечего — пакет не шлём вовсе.
	if len(s.cands) == 0 && len(s.ids) == 0 &&
		mov.Version == cli.SentVersion && tick-cli.SentTick < StaleTicks {
		s.Skipped++
		return
	}

	b := proto.Buf{B: s.N.Buf()[:0], Max: proto.MaxPacket}
	b.U8(proto.GSnap)
	b.U32(selfID)
	b.U32(tick)
	b.U32(cli.Seq)

	b.U16(uint16(len(s.cands) + 1))
	b.Entity(proto.Entity{ID: selfID, X: px, Z: pz, Flags: proto.FlagSelf})
	for _, c := range s.cands {
		b.Entity(c.e)
	}
	b.U16(uint16(len(s.ids)))
	for _, id := range s.ids {
		b.U32(id)
	}

	if b.Over {
		// Сюда попасть нельзя: место посчитано выше. Если всё же попали,
		// пакет битый — выкидываем и считаем, молча портить нельзя.
		s.Overflow++
		s.N.Release(b.B)
		return
	}

	// Пометки ставим только после того, как пакет принят в очередь.
	// Иначе хаб считает соседа отправленным, а клиент о нём не узнал:
	// движение потеряется до страховки StaleTicks, а пропажа — навсегда,
	// сущности в гриде уже нет, повторить про неё будет некому.
	if !s.N.Send(selfID, b.B) {
		s.N.Release(b.B)
		return
	}

	for _, c := range s.cands {
		known.Set(c.key, c.e.ID, c.version, tick)
	}
	for _, g := range s.gone {
		known.Delete(g.Key)
	}
	cli.SentVersion, cli.SentTick = mov.Version, tick

	s.Entities += len(s.cands) + 1
	s.Packets++
}

// Решаем, попадёт ли сосед в снапшот этого игрока в этом тике.
func (s *Snapshot) consider(tick uint32, known *component.Known,
	e *grid.Entry, key uint32, d2 float32) {

	oldID, ver, lastSent, ok := known.Get(key)
	stale := tick - lastSent
	if ok && oldID != e.ObjectID {
		ok = false // номер сущности занял другой игрок
	}
	if ok && ver == e.Version && stale < StaleTicks {
		return // не двигался и недавно отправляли
	}
	if ok && !dueThisTick(tick, key, d2) && stale < StaleTicks {
		return // дальний, его очередь не в этом тике
	}

	flags := uint8(0)
	if e.Ghost {
		flags = proto.FlagGhost
	}
	s.cands = append(s.cands, cand{
		key:     key,
		e:       proto.Entity{ID: e.ObjectID, X: e.X, Z: e.Z, Flags: flags},
		version: e.Version,
		d2:      d2,
		stale:   stale,
	})
}

// Кольца: чем дальше сосед, тем реже про него говорим.
// Сдвиг по номеру, чтобы дальние не пришли все разом.
func dueThisTick(tick, key uint32, d2 float32) bool {
	near2 := float32(ViewRange * ringNear * ViewRange * ringNear)
	mid2 := float32(ViewRange * ringMid * ViewRange * ringMid)
	switch {
	case d2 <= near2:
		return true
	case d2 <= mid2:
		return (tick+key)%periodMid == 0
	default:
		return (tick+key)%periodFar == 0
	}
}

// Сначала те, про кого давно молчали, потом ближние.
func sortCands(c []cand) {
	sort.Slice(c, func(i, j int) bool {
		si, sj := c[i].stale >= StaleTicks, c[j].stale >= StaleTicks
		if si != sj {
			return si
		}
		return c[i].d2 < c[j].d2
	})
}
