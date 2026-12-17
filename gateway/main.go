// Шлюз: единственное, что видно снаружи.
// Держит соединения клиентов и раздаёт трафик хабам.
//
//	go run ./gateway -hubs 127.0.0.1:7810,127.0.0.1:7811 -split 1000
package main

import (
	"flag"
	"log"
	"math/rand/v2"
	"mmo/proto"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"
)

type client struct {
	id       uint32
	addr     netip.AddrPort
	hub      uint8
	lastSeen time.Time
}

// Пакет, доехавший до главного цикла.
type msg struct {
	fromClient bool
	addr       netip.AddrPort
	data       []byte
}

type gateway struct {
	cl     *net.UDPConn // к клиентам
	hb     *net.UDPConn // к хабам
	hubs   []*net.UDPAddr
	split  float32 // граница между хабом 0 и хабом 1
	world  float32 // ширина мира
	byAddr map[netip.AddrPort]*client
	byID   map[uint32]*client
	nextID uint32

	// Карты трогает только главный цикл, поэтому замков тут нет.
	// Сокеты читают свои горутины и складывают всё сюда.
	in chan msg

	// счётчики за секунду, чтобы видеть, где теряются пакеты
	nFromClients, nToHubs, nFromHubs, nToClients atomic.Int64
	nDropped                                     atomic.Int64
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7777", "адрес для клиентов")
	hubAddr := flag.String("hubaddr", "127.0.0.1:7800", "адрес для хабов")
	hubs := flag.String("hubs", "127.0.0.1:7810,127.0.0.1:7811", "адреса хабов по порядку")
	split := flag.Float64("split", 1000, "граница между кусками")
	world := flag.Float64("world", 2000, "ширина мира: новые игроки появляются где угодно внутри")
	flag.Parse()

	g := &gateway{
		split:  float32(*split),
		world:  float32(*world),
		byAddr: map[netip.AddrPort]*client{},
		byID:   map[uint32]*client{},
	}
	for _, s := range strings.Split(*hubs, ",") {
		a, err := net.ResolveUDPAddr("udp", strings.TrimSpace(s))
		must(err)
		g.hubs = append(g.hubs, a)
	}

	la, err := net.ResolveUDPAddr("udp", *addr)
	must(err)
	g.cl, err = net.ListenUDP("udp", la)
	must(err)
	tuneBuffers(g.cl)
	ha, err := net.ResolveUDPAddr("udp", *hubAddr)
	must(err)
	g.hb, err = net.ListenUDP("udp", ha)
	must(err)
	tuneBuffers(g.hb)

	log.Printf("шлюз: клиенты на %s, хабы на %s (%d шт.)", *addr, *hubAddr, len(g.hubs))

	g.in = make(chan msg, 8192)
	go g.read(g.cl, true)
	go g.read(g.hb, false)

	go g.report()

	// Один хозяин у состояния: все пакеты разбирает этот цикл.
	for m := range g.in {
		if m.fromClient {
			g.fromClient(m.addr, m.data)
		} else {
			g.fromHub(m.data)
		}
	}
}

// Раз в секунду: сколько пакетов прошло в каждую сторону.
// Если «к клиентам» заметно меньше, чем «от хабов», теряет шлюз.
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
	{
		r := &proto.Rd{B: data}
		switch r.U8() {
		case proto.CHello:
			c := g.byAddr[from]
			if c == nil {
				g.nextID++
				c = &client{id: g.nextID, addr: from}
				g.byAddr[from] = c
				g.byID[c.id] = c
				// Появляемся в случайной точке мира, а хаб выбираем по иксу.
				x := 50 + rand.Float32()*(g.world-100)
				z := 50 + rand.Float32()*(g.world-100)
				c.hub = 0
				if x >= g.split {
					c.hub = 1
				}
				g.toHub(c.hub, joinMsg(c.id, x, z, 0))
				log.Printf("игрок %d вошёл (%s), точка (%.0f, %.0f), хаб %d", c.id, from, x, z, c.hub)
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
}

// ---------- со стороны хабов ----------

func (g *gateway) fromHub(msg []byte) {
	{
		r := &proto.Rd{B: msg}
		switch r.U8() {
		case proto.GSnap:
			// Переклеиваем заголовок: клиенту нужен номер хаба, а не его id.
			id := r.U32()
			c := g.byID[id]
			if c == nil {
				return
			}
			tick, lastSeq, cnt := r.U32(), r.U32(), r.U16()
			var b proto.Buf
			b.U8(proto.SSnapshot)
			b.U32(tick)
			b.U32(lastSeq)
			b.U8(c.hub)
			b.U16(cnt)
			b.B = append(b.B, msg[r.Pos:]...)
			g.cl.WriteToUDPAddrPort(b.B, c.addr)
			g.nToClients.Add(1)

		case proto.GHandoff:
			// Хаб отдал игрока соседу: переставляем маршрут.
			id, target := r.U32(), r.U8()
			x, z, seq := r.F32(), r.F32(), r.U32()
			c := g.byID[id]
			if c == nil || r.Err || int(target) >= len(g.hubs) {
				return
			}
			g.toHub(target, joinMsg(id, x, z, seq))
			c.hub = target
			log.Printf("игрок %d переехал на хаб %d, клиент этого не заметил", id, target)

		case proto.GBorder:
			// Приграничную полосу одного хаба отдаём соседям как призраков.
			from := r.U8()
			cnt := r.U16()
			var b proto.Buf
			b.U8(proto.HGhosts)
			b.U16(cnt)
			b.B = append(b.B, msg[r.Pos:]...)
			for i := range g.hubs {
				if uint8(i) != from {
					g.toHub(uint8(i), b.B)
				}
			}
		}
	}
}

func joinMsg(id uint32, x, z float32, seq uint32) []byte {
	var b proto.Buf
	b.U8(proto.HJoin)
	b.U32(id)
	b.F32(x)
	b.F32(z)
	b.U32(seq)
	return b.B
}

func (g *gateway) toHub(i uint8, msg []byte) {
	if int(i) < len(g.hubs) {
		g.hb.WriteToUDP(msg, g.hubs[i])
		g.nToHubs.Add(1)
	}
}

// Хаб отправляет снапшоты всплеском: сотни пакетов за доли миллисекунды.
// Буфер сокета по умолчанию такой всплеск не вмещает, и ядро молча
// выбрасывает лишнее. Просим побольше; сколько дали на самом деле,
// зависит от системных настроек.
func tuneBuffers(c *net.UDPConn) {
	const want = 8 << 20 // 8 МБ
	if err := c.SetReadBuffer(want); err != nil {
		log.Printf("буфер чтения: %v", err)
	}
	if err := c.SetWriteBuffer(want); err != nil {
		log.Printf("буфер записи: %v", err)
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
