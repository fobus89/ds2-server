// Статический грид: мир заранее порезан на клетки, память выделена один раз.
// Клетка находится делением координаты, поиска нет.
//
// В записи лежит всё, что нужно снапшоту. Поэтому при сборке снапшота
// мы ни разу не лезем за компонентами по сущности: данные клетки
// идут подряд в памяти.
package grid

import "github.com/mlange-42/ark/ecs"

type Entry struct {
	Entity   ecs.Entity
	ObjectID uint32
	X, Z     float32
	Version  uint32
	Ghost    bool
}

type Cell struct {
	Objects []Entry
}

type loc struct {
	cell  int
	index int
}

type Grid struct {
	minX, minZ float32
	cellSize   float32
	cols, rows int
	cells      []Cell
	where      []loc // по номеру сущности: где она лежит
}

func New(minX, minZ, width, height, cellSize float32, capacity int) *Grid {
	cols := int(width/cellSize) + 1
	rows := int(height/cellSize) + 1
	g := &Grid{
		minX: minX, minZ: minZ, cellSize: cellSize,
		cols: cols, rows: rows,
		cells: make([]Cell, cols*rows),
	}
	g.grow(capacity)
	return g
}

func (g *Grid) grow(n int) {
	for len(g.where) <= n {
		g.where = append(g.where, loc{cell: -1})
	}
}

func (g *Grid) cellOf(x, z float32) int {
	cx := clamp(int((x-g.minX)/g.cellSize), 0, g.cols-1)
	cz := clamp(int((z-g.minZ)/g.cellSize), 0, g.rows-1)
	return cz*g.cols + cx
}

func (g *Grid) Add(e Entry) {
	key := int(e.Entity.ID())
	g.grow(key)
	c := g.cellOf(e.X, e.Z)
	g.cells[c].Objects = append(g.cells[c].Objects, e)
	g.where[key] = loc{cell: c, index: len(g.cells[c].Objects) - 1}
}

// Move обновляет запись. Если клетка та же, правим на месте,
// без перекладывания: при 30 тиках это основной случай.
func (g *Grid) Move(e Entry) {
	key := int(e.Entity.ID())
	g.grow(key)
	l := g.where[key]
	if l.cell < 0 {
		g.Add(e)
		return
	}
	if c := g.cellOf(e.X, e.Z); c == l.cell {
		g.cells[c].Objects[l.index] = e
		return
	}
	g.Remove(e.Entity)
	g.Add(e)
}

// Remove вынимает сущность, затыкая дырку последней записью клетки.
func (g *Grid) Remove(entity ecs.Entity) {
	key := int(entity.ID())
	g.grow(key)
	l := g.where[key]
	if l.cell < 0 {
		return
	}
	objs := g.cells[l.cell].Objects
	last := len(objs) - 1
	if l.index != last {
		objs[l.index] = objs[last]
		g.where[objs[l.index].Entity.ID()] = loc{cell: l.cell, index: l.index}
	}
	g.cells[l.cell].Objects = objs[:last]
	g.where[key] = loc{cell: -1}
}

// Around обходит клетки вокруг точки. rings=1 это квадрат три на три.
func (g *Grid) Around(x, z float32, rings int, fn func(*Entry)) {
	cx := clamp(int((x-g.minX)/g.cellSize), 0, g.cols-1)
	cz := clamp(int((z-g.minZ)/g.cellSize), 0, g.rows-1)
	for dz := -rings; dz <= rings; dz++ {
		zz := cz + dz
		if zz < 0 || zz >= g.rows {
			continue
		}
		row := zz * g.cols
		for dx := -rings; dx <= rings; dx++ {
			xx := cx + dx
			if xx < 0 || xx >= g.cols {
				continue
			}
			objs := g.cells[row+xx].Objects
			for i := range objs {
				fn(&objs[i])
			}
		}
	}
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
