// Хаб: один процесс, один кусок карты, один игровой цикл.
// Клиентов не видит — весь обмен идёт через шлюз по UDP.
//
//	go run ./hub -id 0 -minx 0    -maxx 1000
//	go run ./hub -id 1 -minx 1000 -maxx 2000
package main

import (
	"flag"
	"log"
	"math"
	"mmo/proto"
	"net"
	"time"
)

const (
	tickRate  = 30
	dt        = 1.0 / tickRate
	moveSpeed = 200.0 // м/с, чтобы в демо быстро доходить до границы
	viewRange = 300.0

	borderStrip = 60.0 // полосу вдоль границы отдаём соседу как призраков
	handoffPast = 5.0  // уходим к соседу только зайдя за черту, иначе дрожь

	maxVisible = 100 // больше сотни соседей одному игроку не шлём
)

type player struct {
	id     uint32
	x, z   float32
	mx, mz float32
	seq    uint32 // последний обработанный ввод
}

type hub struct {
	id         uint8
	minX, maxX float32
	conn       *net.UDPConn
	gw         *net.UDPAddr
	players    map[uint32]*player
	ghosts     []proto.Entity // чужие из-за границы: только показать
	tick       uint32
	in         chan []byte

	// счётчики скорости за последнюю секунду
	statFrom  time.Time
	statTicks int
	statSum   time.Duration
	statMax   time.Duration
	statSend  time.Duration // из них на отправку снапшотов
	statPkt   int           // пакетов отправлено
	statClip  int
}

func main() {
	id := flag.Int("id", 0, "номер хаба")
	minX := flag.Float64("minx", 0, "левая граница куска")
	maxX := flag.Float64("maxx", 1000, "правая граница куска")
	addr := flag.String("addr", "127.0.0.1:7810", "свой адрес")
	gwAddr := flag.String("gw", "127.0.0.1:7800", "адрес шлюза")
	flag.Parse()

	la, err := net.ResolveUDPAddr("udp", *addr)
	must(err)
	conn, err := net.ListenUDP("udp", la)
	must(err)
	tuneBuffers(conn)
	gw, err := net.ResolveUDPAddr("udp", *gwAddr)
	must(err)

	h := &hub{
		id: uint8(*id), minX: float32(*minX), maxX: float32(*maxX),
		conn: conn, gw: gw,
		players: map[uint32]*player{},
		in:      make(chan []byte, 4096),
	}

	go h.read()
	log.Printf("хаб %d ведёт x=[%.0f..%.0f], %d тиков/с", h.id, h.minX, h.maxX, tickRate)

	h.statFrom = time.Now()
	ticker := time.NewTicker(time.Second / tickRate)
	defer ticker.Stop()
	for range ticker.C {
		h.step()
	}
}

func (h *hub) read() {
	buf := make([]byte, 64*1024)
	for {
		n, _, err := h.conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		msg := make([]byte, n)
		copy(msg, buf[:n])
		h.in <- msg
	}
}

func (h *hub) step() {
	started := time.Now()

	h.tick++
	h.drain()
	h.move()
	h.handoff()

	sendStarted := time.Now()
	h.sendSnapshots()
	h.sendBorder()
	h.statSend += time.Since(sendStarted)

	h.stats(time.Since(started))
}

// Раз в секунду печатаем, сколько стоит тик.
// Бюджет одного тика при 30 в секунду — 33 мс.
func (h *hub) stats(d time.Duration) {
	h.statTicks++
	h.statSum += d
	if d > h.statMax {
		h.statMax = d
	}
	if time.Since(h.statFrom) < time.Second {
		return
	}
	avg := h.statSum / time.Duration(h.statTicks)
	send := h.statSend / time.Duration(h.statTicks)
	log.Printf("хаб %d: тиков/с=%d тик сред=%.1f мс (отправка %.1f мс, %d пакетов) макс=%.1f мс игроков=%d призраков=%d обрезано=%d",
		h.id, h.statTicks,
		float64(avg.Microseconds())/1000,
		float64(send.Microseconds())/1000,
		h.statPkt/h.statTicks,
		float64(h.statMax.Microseconds())/1000,
		len(h.players), len(h.ghosts), h.statClip)
	h.statFrom, h.statTicks, h.statSum, h.statMax = time.Now(), 0, 0, 0
	h.statSend, h.statPkt, h.statClip = 0, 0, 0
}

// Разбираем всё, что прислал шлюз с прошлого тика.
func (h *hub) drain() {
	for {
		select {
		case msg := <-h.in:
			r := &proto.Rd{B: msg}
			switch r.U8() {
			case proto.HJoin:
				p := &player{id: r.U32()}
				p.x, p.z, p.seq = r.F32(), r.F32(), r.U32()
				if !r.Err {
					h.players[p.id] = p
					log.Printf("хаб %d: игрок %d здесь (%.0f, %.0f)", h.id, p.id, p.x, p.z)
				}
			case proto.HInput:
				id, seq := r.U32(), r.U32()
				mx, mz := r.F32(), r.F32()
				_ = r.U8() // кнопки: в демо не используем
				if p := h.players[id]; p != nil && !r.Err && seq > p.seq {
					p.mx, p.mz, p.seq = mx, mz, seq
				}
			case proto.HLeave:
				delete(h.players, r.U32())
			case proto.HGhosts:
				n := int(r.U16())
				h.ghosts = h.ghosts[:0]
				for i := 0; i < n && !r.Err; i++ {
					h.ghosts = append(h.ghosts, r.Entity())
				}
			}
		default:
			return
		}
	}
}

func (h *hub) move() {
	for _, p := range h.players {
		mx, mz := clampDir(p.mx, p.mz)
		p.x += mx * moveSpeed * dt
		p.z += mz * moveSpeed * dt
	}
}

// Ушёл за свой кусок — отдаём соседу вместе с состоянием.
func (h *hub) handoff() {
	for id, p := range h.players {
		var target uint8
		switch {
		case p.x < h.minX-handoffPast:
			target = h.id - 1
		case p.x > h.maxX+handoffPast:
			target = h.id + 1
		default:
			continue
		}
		var b proto.Buf
		b.U8(proto.GHandoff)
		b.U32(id)
		b.U8(target)
		b.F32(p.x)
		b.F32(p.z)
		b.U32(p.seq)
		h.conn.WriteToUDP(b.B, h.gw)
		delete(h.players, id)
		log.Printf("хаб %d: игрок %d ушёл к хабу %d (x=%.0f)", h.id, id, target, p.x)
	}
}

// Каждому своему игроку — кто вокруг. Призраки идут с флагом.
func (h *hub) sendSnapshots() {
	for _, me := range h.players {
		var b proto.Buf
		b.U8(proto.GSnap)
		b.U32(me.id)
		b.U32(h.tick)
		b.U32(me.seq)
		cnt := len(b.B)
		b.U16(0)

		n := 0
		b.Entity(proto.Entity{ID: me.id, X: me.x, Z: me.z, Flags: proto.FlagSelf})
		n++
		clipped := false
		for _, o := range h.players {
			if n >= maxVisible {
				clipped = true
				break
			}
			if o.id != me.id && near(me.x, me.z, o.x, o.z) {
				b.Entity(proto.Entity{ID: o.id, X: o.x, Z: o.z})
				n++
			}
		}
		for _, g := range h.ghosts {
			if n >= maxVisible {
				clipped = true
				break
			}
			if near(me.x, me.z, g.X, g.Z) {
				g.Flags = proto.FlagGhost
				b.Entity(g)
				n++
			}
		}
		if clipped {
			h.statClip++
		}
		b.B[cnt] = byte(n)
		b.B[cnt+1] = byte(n >> 8)
		h.conn.WriteToUDP(b.B, h.gw)
		h.statPkt++
	}
}

// Кто стоит у края — тех отдаём соседям, чтобы там нас видели.
func (h *hub) sendBorder() {
	var b proto.Buf
	b.U8(proto.GBorder)
	b.U8(h.id)
	cnt := len(b.B)
	b.U16(0)

	n := 0
	for _, p := range h.players {
		if p.x-h.minX < borderStrip || h.maxX-p.x < borderStrip {
			b.Entity(proto.Entity{ID: p.id, X: p.x, Z: p.z})
			n++
		}
	}
	b.B[cnt] = byte(n)
	b.B[cnt+1] = byte(n >> 8)
	h.conn.WriteToUDP(b.B, h.gw)
}

func near(ax, az, bx, bz float32) bool {
	dx, dz := float64(ax-bx), float64(az-bz)
	return dx*dx+dz*dz <= viewRange*viewRange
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

// См. тот же комментарий в шлюзе: всплески снапшотов не влезают
// в буфер сокета по умолчанию.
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
