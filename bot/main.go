// Боты вместо Unity: появляются в случайных точках мира, бродят,
// сами пересекают границу хабов.
//
// Все боты живут в одном процессе, но нарочно устроены дёшево:
// один общий таймер на всех и чтение без лишних системных вызовов.
// Иначе на тысячах ботов этот процесс отбирает процессор у хабов,
// которые мы и пытаемся измерить.
//
//	go run ./bot -n 2000
package main

import (
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"mmo/proto"
	"net"
	"sync/atomic"
	"time"
)

const (
	world    = 2000 // должно совпадать с -world у шлюза
	edge     = 25   // ближе этого к краю бот разворачивается
	sendRate = 30   // вводов в секунду от каждого бота
)

type bot struct {
	idx  int
	conn net.Conn
	rnd  *rand.Rand

	seq      uint32
	mx, mz   float32
	idle     bool // стоит на месте
	nextTurn time.Time

	// Свой маленький мир: кого бот сейчас видит.
	// Раньше сервер слал всех каждый тик, теперь только изменения,
	// поэтому помнить соседей должен клиент.
	world    map[uint32]proto.Entity
	lastTick uint32 // снапшоты старше этого — опоздавшие

	// пишет читающая горутина, читает отправляющая
	x, z atomic.Int64
	hub  atomic.Int32
	near atomic.Int32
}

var (
	sent  atomic.Int64 // отправлено вводов
	recvd atomic.Int64 // получено снапшотов
	joins atomic.Int64 // сколько ботов вошло
	stale atomic.Int64 // снапшотов выброшено как опоздавшие
)

func main() {
	n := flag.Int("n", 100, "сколько ботов")
	addr := flag.String("addr", "127.0.0.1:7777", "адрес шлюза")
	secs := flag.Int("t", 0, "сколько секунд ходить; 0 — пока не остановишь (Ctrl+C)")
	idle := flag.Float64("idle", 0.3, "доля ботов, которые стоят на месте (как в игре: торгуют, болтают, афк)")
	flag.Parse()

	stop := time.Now().Add(100 * time.Hour)
	if *secs > 0 {
		stop = time.Now().Add(time.Duration(*secs) * time.Second)
	}

	bots := make([]*bot, 0, *n)
	for i := 0; i < *n; i++ {
		conn, err := net.Dial("udp", *addr)
		if err != nil {
			log.Fatalf("бот %d: %v", i, err)
		}
		b := &bot{idx: i, conn: conn, rnd: rand.New(rand.NewPCG(uint64(i)+1, 42)),
			world: map[uint32]proto.Entity{}}
		b.idle = b.rnd.Float64() < *idle
		b.mx, b.mz = randDir(b.rnd)
		bots = append(bots, b)
		go b.read()
		conn.Write([]byte{proto.CHello})
	}
	fmt.Printf("запущено ботов: %d\n", len(bots))

	go report(bots)

	// Один таймер на всех вместо таймера на каждого бота.
	t := time.NewTicker(time.Second / sendRate)
	defer t.Stop()
	for time.Now().Before(stop) {
		now := <-t.C
		for _, b := range bots {
			b.sendInput(now)
		}
	}

	for _, b := range bots {
		b.conn.Write([]byte{proto.CBye})
		b.conn.Close()
	}
}

func randDir(r *rand.Rand) (float32, float32) {
	a := r.Float64() * 2 * math.Pi
	return float32(math.Cos(a)), float32(math.Sin(a))
}

func (b *bot) sendInput(now time.Time) {
	if b.idle {
		// Стоящий игрок всё равно шлёт ввод, просто нулевой:
		// так сервер видит, что он жив, но версия его не меняется.
		b.seq++
		var buf proto.Buf
		buf.U8(proto.CInput)
		buf.U32(b.seq)
		buf.F32(0)
		buf.F32(0)
		buf.U8(0)
		if _, err := b.conn.Write(buf.B); err == nil {
			sent.Add(1)
		}
		return
	}
	if now.After(b.nextTurn) {
		b.mx, b.mz = randDir(b.rnd)
		b.nextTurn = now.Add(time.Duration(2+b.rnd.IntN(6)) * time.Second)
	}
	// У самого края разворачиваемся. Полосу разворота держим узкой:
	// широкая загоняет ботов в середину карты, потому что развернувшийся
	// идёт внутрь весь остаток своего отрезка, а он длиной до полутора
	// километров. Тогда края пустеют, и нагрузка перестаёт быть ровной.
	x, z := float32(b.x.Load()), float32(b.z.Load())
	turned := false
	if x < proto.WorldMinX+edge && b.mx < 0 || x > proto.WorldMaxX-edge && b.mx > 0 {
		b.mx, turned = -b.mx, true
	}
	if z < proto.WorldMinZ+edge && b.mz < 0 || z > proto.WorldMaxZ-edge && b.mz > 0 {
		b.mz, turned = -b.mz, true
	}
	if turned {
		// И отрезок начинаем заново, чтобы не улетать от стены насквозь.
		b.nextTurn = now.Add(time.Duration(1+b.rnd.IntN(3)) * time.Second)
	}

	b.seq++
	var buf proto.Buf
	buf.U8(proto.CInput)
	buf.U32(b.seq)
	buf.F32(b.mx)
	buf.F32(b.mz)
	buf.U8(0)
	if _, err := b.conn.Write(buf.B); err == nil {
		sent.Add(1)
	}
}

// Блокирующее чтение без дедлайнов: горутина спит, пока не придёт пакет.
func (b *bot) read() {
	buf := make([]byte, 64*1024)
	for {
		n, err := b.conn.Read(buf)
		if err != nil {
			return
		}
		r := &proto.Rd{B: buf[:n]}
		switch r.U8() {
		case proto.SWelcome:
			if b.hub.Load() == 0 {
				joins.Add(1)
			}
			b.hub.Store(0)

		case proto.SSnapshot:
			recvd.Add(1)
			tick, _, hub, nUpd := r.U32(), r.U32(), r.U8(), r.U16()
			// Снапшот теперь дельта, и применять её задом наперёд нельзя:
			// картина мира у клиента испортится. UDP пакеты переставляет,
			// так что опоздавшие просто выбрасываем.
			// Сменился хаб — старое забываем сразу, иначе соседи
			// с прошлого хаба зависнут навсегда. И отсчёт тиков
			// начинаем заново: у нового хаба он свой.
			if int32(hub) != b.hub.Load() {
				clear(b.world)
				b.hub.Store(int32(hub))
				b.lastTick = 0
			}
			if tick <= b.lastTick {
				stale.Add(1)
				continue
			}
			b.lastTick = tick
			for i := 0; i < int(nUpd) && !r.Err; i++ {
				e := r.Entity()
				if e.Flags&proto.FlagSelf != 0 {
					b.x.Store(int64(e.X))
					b.z.Store(int64(e.Z))
					continue
				}
				b.world[e.ID] = e // появился или сдвинулся
			}
			nDel := r.U16()
			for i := 0; i < int(nDel) && !r.Err; i++ {
				delete(b.world, r.U32()) // пропал из виду
			}
			b.near.Store(int32(len(b.world)))
		}
	}
}

// Раз в секунду одна строка на всех: успевают ли боты и что они видят.
func report(bots []*bot) {
	var lastSent, lastRecvd int64
	for range time.Tick(time.Second) {
		s, rc := sent.Load(), recvd.Load()
		ds, dr := s-lastSent, rc-lastRecvd
		lastSent, lastRecvd = s, rc

		perHub := map[int32]int{}
		totalNear := 0
		for _, b := range bots {
			perHub[b.hub.Load()]++
			totalNear += int(b.near.Load())
		}
		want := int64(len(bots)) * sendRate
		idle := 0
		for _, b := range bots {
			if b.idle {
				idle++
			}
		}
		fmt.Printf("боты: %d (стоят %d), ввод %d/с (надо %d), снапшотов %d/с (надо %d), опоздавших %d, рядом в среднем %d, по хабам %v\n",
			len(bots), idle, ds, want, dr, want, stale.Swap(0), totalNear/max(len(bots), 1), perHub)
	}
}
