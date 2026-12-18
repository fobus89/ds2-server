package command

import (
	"mmo/hub/component"
	"mmo/hub/grid"
	"mmo/hub/world"
	"mmo/proto"

	"github.com/mlange-42/ark/ecs"
)

// Player — команды про игрока. Мапперы живут здесь, а не в мире:
// это набор компонентов именно игрока, у мобов он будет свой.
type Player struct {
	w     *world.World
	make  *ecs.Map5[component.Position, component.Movement, component.WorldObject, component.Client, component.Known]
	input *ecs.Map2[component.Movement, component.Client]
	obj   *ecs.Map1[component.WorldObject]
}

func NewPlayer(w *world.World) *Player {
	return &Player{
		w: w,
		make: ecs.NewMap5[component.Position, component.Movement,
			component.WorldObject, component.Client, component.Known](w.ECS),
		input: ecs.NewMap2[component.Movement, component.Client](w.ECS),
		obj:   ecs.NewMap1[component.WorldObject](w.ECS),
	}
}

func (p *Player) Commands() []Command {
	return []Command{
		{Opcode: proto.HJoin, Handle: p.join},
		{Opcode: proto.HInput, Handle: p.input_},
		{Opcode: proto.HLeave, Handle: p.leave},
	}
}

// Spawn заводит сущность игрока и кладёт её в грид.
func (p *Player) Spawn(objectID uint32, x, z float32, seq uint32, ghost bool, owner uint8) ecs.Entity {
	e := p.make.NewEntityFn(func(pos *component.Position, mov *component.Movement,
		obj *component.WorldObject, cli *component.Client, known *component.Known) {
		*pos = component.Position{X: x, Z: z}
		*mov = component.Movement{}
		*obj = component.WorldObject{ObjectID: objectID, Ghost: ghost, Owner: owner}
		*cli = component.Client{Seq: seq}
		known.Reset()
	})
	// Сущность известна только после создания, поэтому дописываем её.
	p.obj.Get(e).Entity = e

	p.w.Bind(objectID, e)
	p.w.Grid.Add(grid.Entry{Entity: e, ObjectID: objectID, X: x, Z: z, Ghost: ghost})
	return e
}

// join — игрок пришёл: новый или передан соседним хабом.
func (p *Player) join(r *proto.Rd) {
	id := r.U32()
	x, z, seq := r.F32(), r.F32(), r.U32()
	if r.Err {
		return
	}
	if e, ok := p.w.ByID(id); ok {
		p.w.Drop(id, e) // пришёл второй раз, старую сущность убираем
	}
	p.Spawn(id, x, z, seq, false, 0)
}

// input_ — ввод игрока. Только записываем намерение, логики здесь нет.
func (p *Player) input_(r *proto.Rd) {
	id, seq := r.U32(), r.U32()
	mx, mz := r.F32(), r.F32()
	_ = r.U8() // кнопки: в демо не используем
	if r.Err {
		return
	}
	e, ok := p.w.ByID(id)
	if !ok {
		return
	}
	mov, cli := p.input.Get(e)
	if seq <= cli.Seq {
		return // опоздавший или повторный пакет
	}
	cli.Seq = seq
	mov.MX, mov.MZ = mx, mz
}

func (p *Player) leave(r *proto.Rd) {
	id := r.U32()
	if e, ok := p.w.ByID(id); ok {
		p.w.Drop(id, e)
	}
}
