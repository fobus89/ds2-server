// Шлюз: единственное, что видно снаружи. Держит соединения клиентов,
// раздаёт трафик хабам и сам решает, сколько хабов нужно.
//
// Хабы — его дети: он их запускает, режет между ними карту и гасит
// лишние. Отдельного координатора нет намеренно — шлюз и так знает
// каждого игрока, его хаб и его место на карте, так что весь нужный
// для решения материал уже здесь.
//
//	go build -o hubbin ./hub
//	go run ./gateway -perhub 500 -maxplayers 5000
package main

import (
	"flag"
	"log"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"mmo/proto"
)

type client struct {
	id       uint32
	addr     netip.AddrPort
	hub      uint8
	x, z     float32 // последнее, что видел шлюз: нужно, чтобы резать по медиане
	lastSeen time.Time
}

type point struct{ x, z float32 }

// Пакет, доехавший до главного цикла.
type msg struct {
	fromClient bool
	addr       netip.AddrPort
	data       []byte
}

type gateway struct {
	cl *net.UDPConn // к клиентам
	hb *net.UDPConn // к хабам

	hubs    []*hub // место в срезе и есть номер хаба; дырка — погасший
	hubBin  string
	hubPort int
	hubAddr string

	epoch      time.Time // общее начало отсчёта тиков для всех хабов
	perHub     int
	maxHubs    int
	maxPlayers int
	verbose    bool
	towns      []point
	townR      float32

	byAddr map[netip.AddrPort]*client
	byID   map[uint32]*client
	nextID uint32

	// Карты и хабов трогает только главный цикл, поэтому замков тут нет.
	// Сокеты читают свои горутины и складывают всё сюда.
	in chan msg

	// счётчики за секунду, чтобы видеть, где теряются пакеты
	nFromClients, nToHubs, nFromHubs, nToClients atomic.Int64
	nDropped                                     atomic.Int64
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7777", "адрес для клиентов")
	hubAddr := flag.String("hubaddr", "127.0.0.1:7800", "адрес для хабов")
	hubBin := flag.String("hubbin", "./hubbin", "исполняемый файл хаба")
	hubPort := flag.Int("hubport", 7810, "с какого порта раздавать адреса хабам")
	perHub := flag.Int("perhub", 500, "сколько игроков тянет один хаб")
	maxPlayers := flag.Int("maxplayers", 5000, "больше в мир не пускаем")
	towns := flag.Int("towns", 4, "сколько городов: игроки появляются вокруг них, а не ровно по миру")
	townR := flag.Float64("townr", 4000, "радиус города")
	verbose := flag.Bool("v", false, "печатать раскладку хабов каждую секунду")
	flag.Parse()

	g := &gateway{
		hubBin: *hubBin, hubPort: *hubPort, hubAddr: *hubAddr,
		epoch:   time.Now(),
		perHub:  *perHub,
		verbose: *verbose,
		townR:   float32(*townR),
		byAddr:  map[netip.AddrPort]*client{},
		byID:    map[uint32]*client{},
	}
	// Хабов ровно столько, сколько нужно на предельное население:
	// клеток в мире 176 x 256, так что в них мы не упрёмся.
	g.maxHubs = *maxPlayers/g.perHub + 2
	if g.maxHubs > 64 {
		g.maxHubs = 64
	}
	g.maxPlayers = *maxPlayers

	// Игроки в Lineage живут не ровным слоем по карте, а в городах:
	// Дион, Гиран, Аден. Ровное распределение по миру такого размера
	// дало бы пустоту, в которой никто никого не видит, и проверять
	// было бы нечего. Поэтому расставляем города.
	for i := 0; i < *towns; i++ {
		g.towns = append(g.towns, point{
			x: proto.WorldMinX + rand.Float32()*(proto.WorldMaxX-proto.WorldMinX),
			z: proto.WorldMinZ + rand.Float32()*(proto.WorldMaxZ-proto.WorldMinZ),
		})
	}

	var err error
	la, err := net.ResolveUDPAddr("udp", *addr)
	must(err)
	g.cl, err = net.ListenUDP("udp", la)
	must(err)
	tuneBuffers("шлюз, сокет клиентов", g.cl)
	ha, err := net.ResolveUDPAddr("udp", *hubAddr)
	must(err)
	g.hb, err = net.ListenUDP("udp", ha)
	must(err)
	tuneBuffers("шлюз, сокет хабов", g.hb)

	if _, err := os.Stat(g.hubBin); err != nil {
		log.Fatalf("не вижу файла хаба %q: %v\nсобери его: go build -o hubbin ./hub", g.hubBin, err)
	}

	// Начинаем с одного хаба на весь мир, дальше по нагрузке.
	id, err := g.start()
	must(err)
	g.hubs[id].minX, g.hubs[id].maxX = proto.WorldMinX, proto.WorldMaxX
	g.hubs[id].minZ, g.hubs[id].maxZ = proto.WorldMinZ, proto.WorldMaxZ
	g.layout()

	log.Printf("шлюз: клиенты на %s, хабы на %s, мир %.0f x %.0f клетками по %.0f, "+
		"по %d игроков на хаб, потолок %d игроков и %d хабов",
		*addr, *hubAddr,
		proto.WorldMaxX-proto.WorldMinX, proto.WorldMaxZ-proto.WorldMinZ, proto.CellSize,
		g.perHub, g.maxPlayers, g.maxHubs)

	g.in = make(chan msg, 8192)
	go g.read(g.cl, true)
	go g.read(g.hb, false)
	go g.report()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	balance := time.NewTicker(time.Second)
	defer balance.Stop()

	// Один хозяин у состояния: всё разбирает этот цикл.
	for {
		select {
		case m := <-g.in:
			if m.fromClient {
				g.fromClient(m.addr, m.data)
			} else {
				g.fromHub(m.data)
			}
		case <-balance.C:
			g.balance()
		case <-stop:
			log.Print("шлюз: выхожу, гашу хабы")
			g.stopAll()
			return
		}
	}
}

// Раз в секунду: сколько пакетов прошло в каждую сторону и сколько
// хабов живо с какой нагрузкой.
func (g *gateway) report() {
	for range time.Tick(time.Second) {
		log.Printf("шлюз: от клиентов %d/с -> хабам %d/с | от хабов %d/с -> клиентам %d/с | не влезло в очередь %d | в очереди %d",
			swap(&g.nFromClients), swap(&g.nToHubs),
			swap(&g.nFromHubs), swap(&g.nToClients),
			swap(&g.nDropped), len(g.in))
	}
}

func swap(c *atomic.Int64) int64 { return c.Swap(0) }

func (g *gateway) read(conn *net.UDPConn, fromClient bool) {
	buf := make([]byte, 64*1024)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil || n < 1 {
			continue
		}
		if fromClient {
			g.nFromClients.Add(1)
		} else {
			g.nFromHubs.Add(1)
		}
		// В демо копируем каждый пакет; в бою здесь нужен пул буферов.
		data := make([]byte, n)
		copy(data, buf[:n])
		select {
		case g.in <- msg{fromClient: fromClient, addr: from, data: data}:
		default:
			// Очередь забита: шлюз не успевает разбирать.
			g.nDropped.Add(1)
		}
	}
}

// ---------- со стороны клиентов ----------

func (g *gateway) fromClient(from netip.AddrPort, data []byte) {
	r := &proto.Rd{B: data}
	switch r.U8() {
	case proto.CHello:
		c := g.byAddr[from]
		if c == nil {
			if len(g.byID) >= g.maxPlayers {
				return // мир полон; настоящему клиенту тут нужен отказ с причиной
			}
			g.nextID++
			c = &client{id: g.nextID, addr: from}
			g.byAddr[from] = c
			g.byID[c.id] = c
			// Появляемся в случайном городе, хаб выбираем по месту.
			t := g.towns[rand.IntN(len(g.towns))]
			c.x = t.x + (rand.Float32()*2-1)*g.townR
			c.z = t.z + (rand.Float32()*2-1)*g.townR
			c.hub = g.hubFor(c.x, c.z)
			g.toHub(c.hub, joinMsg(c.id, c.x, c.z, 0))
			log.Printf("игрок %d вошёл (%s), точка (%.0f, %.0f), хаб %d", c.id, from, c.x, c.z, c.hub)
		}
		c.lastSeen = time.Now()
		var b proto.Buf
		b.U8(proto.SWelcome)
		b.U32(c.id)
		g.cl.WriteToUDPAddrPort(b.B, from)

	case proto.CInput:
		c := g.byAddr[from]
		if c == nil {
			return
		}
		c.lastSeen = time.Now()
		seq, mx, mz := r.U32(), r.F32(), r.F32()
		btn := r.U8()
		if r.Err {
			return
		}
		var b proto.Buf
		b.U8(proto.HInput)
		b.U32(c.id)
		b.U32(seq)
		b.F32(mx)
		b.F32(mz)
		b.U8(btn)
		g.toHub(c.hub, b.B) // вот и вся маршрутизация

	case proto.CBye:
		if c := g.byAddr[from]; c != nil {
			var b proto.Buf
			b.U8(proto.HLeave)
			b.U32(c.id)
			g.toHub(c.hub, b.B)
			delete(g.byAddr, from)
			delete(g.byID, c.id)
			log.Printf("игрок %d вышел", c.id)
		}
	}
}

// ---------- со стороны хабов ----------

func (g *gateway) fromHub(m []byte) {
	r := &proto.Rd{B: m}
	switch r.U8() {
	case proto.GSnap:
		// Переклеиваем заголовок: клиенту нужен номер хаба, а не его id.
		id := r.U32()
		c := g.byID[id]
		if c == nil {
			return
		}
		tick, lastSeq, cnt := r.U32(), r.U32(), r.U16()
		at := r.Pos
		var b proto.Buf
		b.U8(proto.SSnapshot)
		b.U32(tick)
		b.U32(lastSeq)
		b.U8(c.hub)
		b.U16(cnt)
		b.B = append(b.B, m[at:]...)
		g.cl.WriteToUDPAddrPort(b.B, c.addr)
		g.nToClients.Add(1)

		// Первой в снапшоте идёт своя сущность: запоминаем, где игрок.
		// Шлюз сам позиций не считает, а резать карту надо по людям.
		if cnt > 0 {
			sr := &proto.Rd{B: m, Pos: at}
			sr.U32()
			x, z := sr.F32(), sr.F32()
			if !sr.Err {
				c.x, c.z = x, z
			}
		}

	case proto.GHandoff:
		// Хаб отдал игрока: куда именно — решаем мы, по иксу.
		// Хаб про соседей не знает и знать не должен, границы меняются.
		id := r.U32()
		r.U8() // кому, по мнению хаба; не доверяем, считаем сами
		x, z, seq := r.F32(), r.F32(), r.U32()
		c := g.byID[id]
		if c == nil || r.Err {
			return
		}
		c.x, c.z = x, z
		target := g.hubFor(x, z)
		if target == c.hub {
			return // хаб отдаёт сам себе: границы только что переехали
		}
		g.toHub(target, joinMsg(id, x, z, seq))
		c.hub = target

	case proto.GBorder:
		// Приграничную полосу отдаём только тем, кто рядом по карте:
		// дальним хабам эти призраки не видны всё равно.
		from, more := r.U8(), r.U8()
		cnt := r.U16()
		if r.Err || int(from) >= len(g.hubs) || g.hubs[from] == nil {
			return
		}
		var b proto.Buf
		b.U8(proto.HGhosts)
		b.U8(from)
		b.U8(more)
		b.U16(cnt)
		b.B = append(b.B, m[r.Pos:]...)

		src := g.hubs[from]
		for i, h := range g.hubs {
			if h == nil || uint8(i) == from {
				continue
			}
			// Касаются ли куски с запасом на радиус обзора: дальним
			// хабам эти призраки не видны всё равно.
			if h.maxX >= src.minX-viewRange && h.minX <= src.maxX+viewRange &&
				h.maxZ >= src.minZ-viewRange && h.minZ <= src.maxZ+viewRange {
				g.toHub(uint8(i), b.B)
			}
		}
	}
}

// Радиус обзора: тот же, что у хаба в system.ViewRange.
const viewRange = proto.CellSize

func joinMsg(id uint32, x, z float32, seq uint32) []byte {
	var b proto.Buf
	b.U8(proto.HJoin)
	b.U32(id)
	b.F32(x)
	b.F32(z)
	b.U32(seq)
	return b.B
}

func (g *gateway) toHub(i uint8, m []byte) {
	if int(i) < len(g.hubs) && g.hubs[i] != nil {
		g.hb.WriteToUDP(m, g.hubs[i].addr)
		g.nToHubs.Add(1)
	}
}

// Хаб отправляет снапшоты всплеском: сотни пакетов за доли миллисекунды.
// Буфер сокета по умолчанию такой всплеск не вмещает, и ядро молча
// выбрасывает лишнее.
//
// Сколько дадут, зависит от системы: в Linux потолок в net.core.rmem_max,
// в macOS в kern.ipc.maxsockbuf, причём ровно потолок macOS не отдаёт.
// Linux вдобавок урезает запрос молча, без ошибки, поэтому в конце
// читаем, что получилось на самом деле.
func tuneBuffers(name string, c *net.UDPConn) {
	sizes := []int{8 << 20, 6 << 20, 4 << 20, 2 << 20, 1 << 20, 512 << 10}
	for _, n := range sizes {
		if c.SetReadBuffer(n) == nil {
			break
		}
	}
	for _, n := range sizes {
		if c.SetWriteBuffer(n) == nil {
			break
		}
	}
	log.Printf("%s: буфер чтения %d КБ", name, readBufSize(c)/1024)
}

// Сколько ядро реально отвело под приём.
func readBufSize(c *net.UDPConn) int {
	rc, err := c.SyscallConn()
	if err != nil {
		return 0
	}
	var size int
	rc.Control(func(fd uintptr) {
		size, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	})
	if runtime.GOOS == "linux" {
		size /= 2
	}
	return size
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
