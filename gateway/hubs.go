package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"sort"
	"syscall"
	"time"

	"mmo/proto"
)

// hub — живой процесс хаба и кусок карты, который он ведёт.
//
// Номер хаба даётся навсегда и никогда не переиспользуется: место в
// g.hubs и есть номер, погасший оставляет дырку. Иначе при каждой
// перестройке номера сдвигались бы, а они едут в пакетах — и полоса
// призраков от одного хаба досталась бы другому.
type hub struct {
	addr *net.UDPAddr
	cmd  *exec.Cmd
	pipe *os.File // пишущий конец трубы; закроется вместе со шлюзом

	minX, maxX float32
	minZ, maxZ float32
	load       int
	warned     bool      // уже сказали, что кусок не режется
	drainUntil time.Time // гасим: ждём, пока игроки уедут к соседям
}

func (h *hub) draining() bool { return !h.drainUntil.IsZero() }

// start поднимает процесс хаба.
//
// Главное здесь — труба. Читающий конец достаётся ребёнку как дескриптор 3,
// пишущий держим мы. Умрёт шлюз любым способом, хоть kill -9 — ядро закроет
// пишущий конец, ребёнок получит конец файла и выйдет сам. Поэтому
// осиротевших хабов не остаётся. Pdeathsig для этого не годится: в macOS
// его просто нет.
func (g *gateway) start() (int, error) {
	id := -1
	for i, h := range g.hubs {
		if h == nil {
			id = i
			break
		}
	}
	if id < 0 {
		id = len(g.hubs)
		g.hubs = append(g.hubs, nil)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", g.hubPort+id)
	cmd := exec.Command(g.hubBin,
		"-id", fmt.Sprint(id),
		"-addr", addr,
		"-gw", g.hubAddr,
		"-epoch", fmt.Sprint(g.epoch.UnixNano()),
	)
	cmd.ExtraFiles = []*os.File{pr} // станет дескриптором 3
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return 0, err
	}
	pr.Close() // читающий конец нужен только ребёнку

	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return 0, err
	}
	g.hubs[id] = &hub{addr: ua, cmd: cmd, pipe: pw}
	log.Printf("шлюз: поднял хаб %d на %s (pid %d)", id, addr, cmd.Process.Pid)
	return id, nil
}

func (g *gateway) kill(id int) {
	h := g.hubs[id]
	if h == nil {
		return
	}
	h.pipe.Close()
	if h.cmd != nil && h.cmd.Process != nil {
		h.cmd.Process.Signal(syscall.SIGTERM)
		go h.cmd.Wait()
	}
	g.hubs[id] = nil
}

// stopAll гасит всех детей на выходе. Если не успеем — их добьёт
// закрытие трубы.
func (g *gateway) stopAll() {
	for i := range g.hubs {
		g.kill(i)
	}
	time.Sleep(300 * time.Millisecond)
}

func (g *gateway) live() []int {
	out := make([]int, 0, len(g.hubs))
	for i, h := range g.hubs {
		if h != nil && !h.draining() {
			out = append(out, i)
		}
	}
	return out
}

// hubFor — чей это кусок карты. Хабов единицы, поэтому обычный перебор.
func (g *gateway) hubFor(x, z float32) uint8 {
	ids := g.live()
	for _, i := range ids {
		h := g.hubs[i]
		if x >= h.minX && x < h.maxX && z >= h.minZ && z < h.maxZ {
			return uint8(i)
		}
	}
	// Точно за краем куска или в щели после перестройки: отдаём ближайшему.
	best, bestD := uint8(0), float32(-1)
	for _, i := range ids {
		h := g.hubs[i]
		dx := axisDist(x, h.minX, h.maxX)
		dz := axisDist(z, h.minZ, h.maxZ)
		d := dx*dx + dz*dz
		if bestD < 0 || d < bestD {
			best, bestD = uint8(i), d
		}
	}
	return best
}

func axisDist(v, lo, hi float32) float32 {
	switch {
	case v < lo:
		return lo - v
	case v > hi:
		return v - hi
	default:
		return 0
	}
}

// layout рассылает хабам их куски. Шлём всем и каждый раз: хаб сам
// промолчит, если у него ничего не изменилось.
func (g *gateway) layout() {
	for i, h := range g.hubs {
		if h == nil {
			continue
		}
		var b proto.Buf
		b.U8(proto.HBounds)
		b.U8(uint8(i))
		b.F32(h.minX)
		b.F32(h.maxX)
		b.F32(h.minZ)
		b.F32(h.maxZ)
		g.toHub(uint8(i), b.B)
	}
}

// balance раз в секунду смотрит на загрузку и решает, добавить хаб или
// убрать. Игроков не трогает: границы поедут, и хабы сами отдадут чужих
// соседям тем же handoff, который уже работает.
func (g *gateway) balance() {
	for _, h := range g.hubs {
		if h != nil {
			h.load = 0
		}
	}
	for _, c := range g.byID {
		if int(c.hub) < len(g.hubs) && g.hubs[c.hub] != nil {
			g.hubs[c.hub].load++
		}
	}

	// Сначала доводим до конца начатое гашение.
	now := time.Now()
	for i, h := range g.hubs {
		if h != nil && h.draining() {
			if h.load == 0 || now.After(h.drainUntil) {
				log.Printf("шлюз: хаб %d опустел, гашу", i)
				g.kill(i)
				g.layout()
			}
			return // одно дело за раз
		}
	}

	ids := g.live()
	if len(ids) == 0 {
		return
	}
	if g.verbose {
		for _, i := range ids {
			h := g.hubs[i]
			log.Printf("шлюз: хаб %d x=[%.0f..%.0f] z=[%.0f..%.0f] игроков %d",
				i, h.minX, h.maxX, h.minZ, h.maxZ, h.load)
		}
	}

	// Перегруженных делим, начиная с самого тяжёлого. Если у кого-то
	// кусок уже не разрезать, переходим к следующему, а не бросаем
	// перебор: иначе один неделимый хаб закрывал бы собой всех прочих.
	byLoad := append([]int(nil), ids...)
	sort.Slice(byLoad, func(a, b int) bool {
		return g.hubs[byLoad[a]].load > g.hubs[byLoad[b]].load
	})
	for _, i := range byLoad {
		if g.hubs[i].load <= g.perHub || len(g.live()) >= g.maxHubs {
			break
		}
		if g.split(i) {
			return
		}
	}

	// Двое вдвоём тянут меньше, чем положено одному — сливаем,
	// если их куски вместе дают прямоугольник.
	for i := 0; i < len(ids); i++ {
		for j := 0; j < len(ids); j++ {
			if i == j {
				continue
			}
			a, b := g.hubs[ids[i]], g.hubs[ids[j]]
			if a.load+b.load < g.perHub*6/10 && g.merge(ids[i], ids[j]) {
				return
			}
		}
	}
}

// split делит кусок хаба надвое и поднимает хаб на вторую половину.
//
// Режем по длинной стороне и по медиане игроков, а не по середине:
// так обе половины получают поровну людей, даже если все столпились
// в одном углу. Поперечный разрез — то, чего не умели полосы: плотный
// город теперь делится и вдоль, и поперёк, пока в куске не станет
// свободно.
func (g *gateway) split(id int) bool {
	h := g.hubs[id]
	byX := h.maxX-h.minX >= h.maxZ-h.minZ

	vs := make([]float32, 0, h.load)
	for _, c := range g.byID {
		if int(c.hub) == id {
			if byX {
				vs = append(vs, c.x)
			} else {
				vs = append(vs, c.z)
			}
		}
	}
	if len(vs) < 2 {
		return false
	}
	sort.Slice(vs, func(a, b int) bool { return vs[a] < vs[b] })
	cut := vs[len(vs)/2]

	lo, hi := h.minZ, h.maxZ
	if byX {
		lo, hi = h.minX, h.maxX
	}
	// Кусок уже в одну клетку: делить нечего. Клетка равна радиусу
	// обзора, уже неё игрок видит кусок насквозь.
	if cut-lo < proto.CellSize || hi-cut < proto.CellSize {
		g.warnOnce(id, h)
		return false
	}
	// Черту кладём по границе клетки: так кусок всегда набор клеток,
	// и игрок у черты не оказывается наполовину в двух хабах.
	cut = snapToCell(cut)
	if cut-lo < proto.CellSize || hi-cut < proto.CellSize {
		g.warnOnce(id, h)
		return false
	}

	nid, err := g.start()
	if err != nil {
		log.Printf("шлюз: не смог поднять хаб: %v", err)
		return false
	}
	nw := g.hubs[nid]
	*nw = hub{addr: nw.addr, cmd: nw.cmd, pipe: nw.pipe,
		minX: h.minX, maxX: h.maxX, minZ: h.minZ, maxZ: h.maxZ}
	if byX {
		nw.minX, h.maxX = cut, cut
	} else {
		nw.minZ, h.maxZ = cut, cut
	}

	along := "z"
	if byX {
		along = "x"
	}
	log.Printf("шлюз: хаб %d был перегружен (%d игроков), режу по %s=%.0f, вторую половину отдаю хабу %d",
		id, h.load, along, cut, nid)
	h.warned = false
	g.layout()
	return true
}

// Черта всегда по границе клетки.
func snapToCell(v float32) float32 {
	n := float32(int32((v - proto.WorldMinX) / proto.CellSize))
	return proto.WorldMinX + n*proto.CellSize
}

// Про неделимый кусок говорим один раз, а не каждую секунду:
// иначе лог превращается в кашу, а чинить это игроками нельзя.
func (g *gateway) warnOnce(id int, h *hub) {
	if h.warned {
		return
	}
	h.warned = true
	log.Printf("шлюз: хаб %d перегружен (%d игроков), но его кусок %.0f x %.0f — это одна клетка, "+
		"делить нечего: толпа стоит плотнее, чем вообще можно разнести по хабам",
		id, h.load, h.maxX-h.minX, h.maxZ-h.minZ)
}

// merge склеивает два куска в один и ставит лишний хаб на гашение.
// Склеить можно только то, что вместе снова даёт прямоугольник:
// иначе кусок перестанет быть прямоугольником и всё остальное
// (выход за край, полоса у края) придётся считать по-другому.
func (g *gateway) merge(a, b int) bool {
	ha, hb := g.hubs[a], g.hubs[b]
	switch {
	case ha.minZ == hb.minZ && ha.maxZ == hb.maxZ && ha.maxX == hb.minX:
		ha.maxX = hb.maxX
	case ha.minZ == hb.minZ && ha.maxZ == hb.maxZ && hb.maxX == ha.minX:
		ha.minX = hb.minX
	case ha.minX == hb.minX && ha.maxX == hb.maxX && ha.maxZ == hb.minZ:
		ha.maxZ = hb.maxZ
	case ha.minX == hb.minX && ha.maxX == hb.maxX && hb.maxZ == ha.minZ:
		ha.minZ = hb.minZ
	default:
		return false // не соседи или вместе не прямоугольник
	}
	log.Printf("шлюз: хабы %d и %d недогружены (%d и %d), сливаю в %d", a, b, ha.load, hb.load, a)
	// Отправляем лишний за край карты: своих у него не останется,
	// и он сам отдаст всех шлюзу обычным handoff.
	hb.minX, hb.maxX = proto.WorldMaxX+proto.CellSize, proto.WorldMaxX+2*proto.CellSize
	hb.minZ, hb.maxZ = proto.WorldMaxZ+proto.CellSize, proto.WorldMaxZ+2*proto.CellSize
	hb.drainUntil = time.Now().Add(3 * time.Second)
	g.layout()
	return true
}
