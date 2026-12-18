// Мир: только то, что общее для всех.
// Про компоненты он ничего не знает — мапперы заводит себе тот,
// кому они нужны. Иначе здесь пришлось бы держать по мапперу
// на каждый вид сущности: игрок, моб, предмет, и так далее.
package world

import (
	"mmo/hub/grid"

	"github.com/mlange-42/ark/ecs"
)

type World struct {
	ECS  *ecs.World
	Grid *grid.Grid
	Tick uint32

	// Единственная карта в хабе, и та вне горячего цикла:
	// нужна только при разборе входящего пакета.
	byID map[uint32]ecs.Entity
}

func New(capacity int, g *grid.Grid) *World {
	return &World{
		ECS:  ecs.NewWorld(capacity),
		Grid: g,
		byID: make(map[uint32]ecs.Entity, capacity),
	}
}

// Bind связывает номер игрока с сущностью.
func (w *World) Bind(objectID uint32, e ecs.Entity) {
	w.byID[objectID] = e
}

// Drop убирает сущность целиком: из индекса, из грида и из мира.
func (w *World) Drop(objectID uint32, e ecs.Entity) {
	delete(w.byID, objectID)
	w.Grid.Remove(e)
	if w.ECS.Alive(e) {
		w.ECS.RemoveEntity(e)
	}
}

func (w *World) ByID(objectID uint32) (ecs.Entity, bool) {
	e, ok := w.byID[objectID]
	return e, ok
}

func (w *World) Count() int { return len(w.byID) }
