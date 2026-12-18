// Системы: вся логика живёт здесь.
package system

import (
	"math"
	"time"

	"mmo/hub/component"
	"mmo/hub/grid"
	"mmo/hub/world"
	"mmo/proto"

	"github.com/mlange-42/ark/ecs"
)

const (
	// Скорость и обзор в единицах Lineage: бег около 150 единиц в секунду,
	// видно на клетку. Радиус обзора равен клетке не случайно — на нём
	// держится и поиск соседей в гриде, и минимальный кусок хаба.
	MoveSpeed = 150.0
	ViewRange = proto.CellSize
)

// Move двигает всех, у кого есть намерение, и обновляет грид.
// Версия растёт только при реальном сдвиге: стоящий не попадёт в снапшот.
//
// Обход через NextTable и GetColumns: колонки идут подряд в памяти,
// это заметно быстрее, чем Next с Get на каждую сущность.
type Move struct {
	W *world.World

	filter *ecs.Filter3[component.Position, component.Movement, component.WorldObject]
}

func (s *Move) Init() {
	s.filter = ecs.NewFilter3[component.Position, component.Movement, component.WorldObject](s.W.ECS)
}

func (s *Move) Update(dt time.Duration) {
	sec := float32(dt.Seconds())
	q := s.filter.Query()
	for q.NextTable() {
		pos, mov, obj := q.GetColumns()
		mov = mov[:len(pos)]
		obj = obj[:len(pos)]

		for i := range pos {
			if obj[i].Ghost {
				continue // призраками распоряжается соседний хаб
			}
			mx, mz := clampDir(mov[i].MX, mov[i].MZ)
			if mx == 0 && mz == 0 {
				continue
			}
			// Край карты: дальше игрок не уходит. Без этого он уползает
			// в пустоту за крайним хабом, и передавать его некому.
			pos[i].X = clamp(pos[i].X+mx*MoveSpeed*sec, proto.WorldMinX, proto.WorldMaxX)
			pos[i].Z = clamp(pos[i].Z+mz*MoveSpeed*sec, proto.WorldMinZ, proto.WorldMaxZ)
			mov[i].Version++

			s.W.Grid.Move(grid.Entry{
				Entity: obj[i].Entity, ObjectID: obj[i].ObjectID,
				X: pos[i].X, Z: pos[i].Z, Version: mov[i].Version,
			})
		}
	}
}

func clampDir(mx, mz float32) (float32, float32) {
	if math.IsNaN(float64(mx)) || math.IsNaN(float64(mz)) {
		return 0, 0
	}
	l := float32(math.Sqrt(float64(mx*mx + mz*mz)))
	if l > 1 {
		return mx / l, mz / l
	}
	return mx, mz
}

func clamp(v, min, max float32) float32 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
