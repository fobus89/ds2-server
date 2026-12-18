package command

import (
	"mmo/hub/component"
	"mmo/hub/grid"
	"mmo/hub/world"
	"mmo/proto"

	"github.com/mlange-42/ark/ecs"
)

// Ghost — приграничные чужаки от соседнего хаба.
// Держим их обычными сущностями с пометкой: так их видит грид,
// и снапшот не отличает их от своих.
type Ghost struct {
	w      *world.World
	player *Player // призрака заводим тем же набором компонентов
	move   *ecs.Map3[component.Position, component.Movement, component.WorldObject]
	filter *ecs.Filter1[component.WorldObject]

	// Полоса соседа приходит кусками: в одну датаграмму она не влезает.
	// Копим увиденное до последнего куска, иначе уборка снесёт тех,
	// кто просто ещё не приехал.
	seen map[uint32]struct{}
	from uint8
	drop []dropped
}

type dropped struct {
	entity   ecs.Entity
	objectID uint32
}

func NewGhost(w *world.World, p *Player) *Ghost {
	return &Ghost{
		w: w, player: p,
		move: ecs.NewMap3[component.Position, component.Movement,
			component.WorldObject](w.ECS),
		filter: ecs.NewFilter1[component.WorldObject](w.ECS),
		seen:   make(map[uint32]struct{}, 256),
	}
}

func (g *Ghost) Commands() []Command {
	return []Command{{Opcode: proto.HGhosts, Handle: g.update}}
}

func (g *Ghost) update(r *proto.Rd) {
	from, more := r.U8(), r.U8()
	n := int(r.U16())
	if r.Err {
		return
	}
	if from != g.from {
		clear(g.seen) // пошла полоса другого соседа
		g.from = from
	}

	for i := 0; i < n && !r.Err; i++ {
		in := r.EntityV()
		g.seen[in.ID] = struct{}{}

		e, ok := g.w.ByID(in.ID)
		if !ok {
			e = g.player.Spawn(in.ID, in.X, in.Z, 0, true, from)
		}
		pos, mov, obj := g.move.Get(e)
		if !obj.Ghost {
			continue // это наш игрок, сосед про него ошибается
		}
		pos.X, pos.Z = in.X, in.Z
		mov.Version = in.Version
		g.w.Grid.Move(grid.Entry{
			Entity: e, ObjectID: in.ID,
			X: in.X, Z: in.Z, Version: in.Version, Ghost: true,
		})
	}

	if more != 0 {
		return // полоса ещё не кончилась, убирать рано
	}

	// Призраков, которых сосед больше не прислал, убираем.
	// Сначала собираем, потом удаляем: во время обхода мир заблокирован.
	g.drop = g.drop[:0]
	q := g.filter.Query()
	for q.NextTable() {
		objs := q.GetColumns()
		for i := range objs {
			if !objs[i].Ghost || objs[i].Owner != from {
				continue // чужих соседей не трогаем, про них скажет их хаб
			}
			if _, ok := g.seen[objs[i].ObjectID]; !ok {
				g.drop = append(g.drop, dropped{objs[i].Entity, objs[i].ObjectID})
			}
		}
	}
	for _, d := range g.drop {
		g.w.Drop(d.objectID, d.entity)
	}
	clear(g.seen)
}
