// Замер: одиночный сервер против хабов.
// Считаем самое дорогое в тике — «кто кого видит».
//
//	go run ./bench
package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	worldW    float32 = 2000
	worldH    float32 = 2000
	viewRange float32 = 300
	ticks             = 60
)

type ent struct {
	id   uint32
	x, z float32
}

// ---------- сетка: клетка = радиус обзора, вокруг смотрим 3x3 ----------

type grid struct {
	cols, rows int
	start      []int32
	items      []ent
}

func newGrid() *grid {
	c := int(math.Ceil(float64(worldW)/float64(viewRange))) + 1
	r := int(math.Ceil(float64(worldH)/float64(viewRange))) + 1
	return &grid{cols: c, rows: r, start: make([]int32, c*r+1)}
}

func (g *grid) cellOf(x, z float32) (int, int) {
	cx := clampi(int(x/viewRange), 0, g.cols-1)
	cz := clampi(int(z/viewRange), 0, g.rows-1)
	return cx, cz
}

// Сортировка подсчётом: два линейных прохода, без аллокаций.
func (g *grid) build(src []ent) {
	for i := range g.start {
		g.start[i] = 0
	}
	for _, e := range src {
		cx, cz := g.cellOf(e.x, e.z)
		g.start[cz*g.cols+cx+1]++
	}
	for i := 1; i < len(g.start); i++ {
		g.start[i] += g.start[i-1]
	}
	if cap(g.items) < len(src) {
		g.items = make([]ent, len(src))
	}
	g.items = g.items[:len(src)]
	cursor := make([]int32, g.cols*g.rows)
	for _, e := range src {
		cx, cz := g.cellOf(e.x, e.z)
		c := cz*g.cols + cx
		g.items[g.start[c]+cursor[c]] = e
		cursor[c]++
	}
}

// Возвращает: сколько увидел и сколько пар проверил.
func (g *grid) see(me ent) (seen, checks int) {
	cx, cz := g.cellOf(me.x, me.z)
	for dz := -1; dz <= 1; dz++ {
		for dx := -1; dx <= 1; dx++ {
			x, z := cx+dx, cz+dz
			if x < 0 || z < 0 || x >= g.cols || z >= g.rows {
				continue
			}
			c := z*g.cols + x
			for _, o := range g.items[g.start[c]:g.start[c+1]] {
				checks++
				if o.id != me.id && near(me, o) {
					seen++
				}
			}
		}
	}
	return
}

func near(a, b ent) bool {
	dx, dz := float64(a.x-b.x), float64(a.z-b.z)
	r := float64(viewRange)
	return dx*dx+dz*dz <= r*r
}

func clampi(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---------- три варианта одного и того же тика ----------

// 1. Одиночный сервер в лоб: каждого с каждым.
func naive(all []ent) (seen, checks int64) {
	for _, me := range all {
		for _, o := range all {
			checks++
			if o.id != me.id && near(me, o) {
				seen++
			}
		}
	}
	return
}

// 2. Одиночный сервер с сеткой: один процесс, одно ядро.
func single(all []ent, g *grid) (seen, checks int64) {
	g.build(all)
	for _, me := range all {
		s, c := g.see(me)
		seen += int64(s)
		checks += int64(c)
	}
	return
}

type hub struct {
	minX, maxX float32
	own        []ent
	withGhosts []ent
	g          *grid
}

//  3. Хабы: мир порезан на K полос, каждая в своей горутине.
//     Приграничные соседи попадают в обе полосы — это и есть призраки.
func hubs(all []ent, hs []hub) (seen, checks int64) {
	for i := range hs {
		hs[i].own = hs[i].own[:0]
		hs[i].withGhosts = hs[i].withGhosts[:0]
	}
	for _, e := range all {
		for i := range hs {
			h := &hs[i]
			if e.x >= h.minX && e.x < h.maxX {
				h.own = append(h.own, e)
			}
			// в полосе видимости от границы — ещё и к соседу, как призрак
			if e.x >= h.minX-viewRange && e.x < h.maxX+viewRange {
				h.withGhosts = append(h.withGhosts, e)
			}
		}
	}

	var sSeen, sChecks int64
	var wg sync.WaitGroup
	for i := range hs {
		wg.Add(1)
		go func(h *hub) {
			defer wg.Done()
			h.g.build(h.withGhosts)
			var s, c int64
			for _, me := range h.own {
				a, b := h.g.see(me)
				s += int64(a)
				c += int64(b)
			}
			atomic.AddInt64(&sSeen, s)
			atomic.AddInt64(&sChecks, c)
		}(&hs[i])
	}
	wg.Wait()
	return sSeen, sChecks
}

// ---------- прогон ----------

type scene struct {
	name    string
	centerX float32 // -1 = разбросать по всему миру
}

func makeWorld(n int, s scene) []ent {
	r := rand.New(rand.NewPCG(7, 11))
	all := make([]ent, n)
	for i := range all {
		all[i].id = uint32(i + 1)
		if s.centerX < 0 {
			all[i].x = r.Float32() * worldW
			all[i].z = r.Float32() * worldH
		} else {
			all[i].x = s.centerX - 100 + r.Float32()*200
			all[i].z = 400 + r.Float32()*200
		}
	}
	return all
}

func bench(fn func() (int64, int64)) (ms float64, checks int64) {
	var times []float64
	for i := 0; i < ticks; i++ {
		t := time.Now()
		_, c := fn()
		times = append(times, float64(time.Since(t).Microseconds())/1000)
		checks = c
	}
	sort.Float64s(times)
	return times[len(times)/2], checks // медиана
}

func main() {
	fmt.Printf("ядер: %d, радиус обзора: %.0f, мир: %.0fx%.0f\n", runtime.NumCPU(), viewRange, worldW, worldH)
	fmt.Printf("при 4 хабах границы проходят по x = 500, 1000, 1500\n\n")

	scenes := []scene{
		{"игроки разбросаны по миру", -1},
		{"толпа целиком внутри одного хаба (x=250)", 250},
		{"толпа стоит на границе хабов (x=500)", 500},
	}

	for _, sc := range scenes {
		fmt.Printf("=== %s ===\n", sc.name)
		fmt.Printf("%-28s %10s %14s %10s\n", "вариант", "тик, мс", "проверок пар", "выигрыш")

		for _, n := range []int{1000, 10000} {
			all := makeWorld(n, sc)
			g := newGrid()

			base, baseChecks := bench(func() (int64, int64) { return naive(all) })
			fmt.Printf("\n%d игроков\n", n)
			fmt.Printf("%-28s %10.2f %14d %10s\n", "один сервер, перебор", base, baseChecks, "1.0x")

			ms, ch := bench(func() (int64, int64) { return single(all, g) })
			fmt.Printf("%-28s %10.2f %14d %9.1fx\n", "один сервер, сетка", ms, ch, base/ms)

			for _, k := range []int{2, 4} {
				hs := make([]hub, k)
				for i := range hs {
					hs[i] = hub{
						minX: float32(i) * worldW / float32(k),
						maxX: float32(i+1) * worldW / float32(k),
						g:    newGrid(),
					}
				}
				hs[k-1].maxX = worldW + 1
				ms, ch := bench(func() (int64, int64) { return hubs(all, hs) })
				fmt.Printf("%-28s %10.2f %14d %9.1fx\n", fmt.Sprintf("%d хаба, сетка в каждом", k), ms, ch, base/ms)
			}
		}
		fmt.Println()
	}
}
