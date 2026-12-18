// Сеть: единственное место, где хаб трогает сокет.
// Игра её не знает, они общаются очередями.
package net

import (
	"log"
	"net"
	"runtime"
	"syscall"
)

// Inbox — входящие пакеты, Outbox — исходящие.
// Между ними нет ничего общего, кроме буферов.
type Net struct {
	conn *net.UDPConn
	gw   *net.UDPAddr

	In     chan []byte
	outbox []chan []byte
	free   chan []byte

	Dropped int64 // очередь отправки была полна
}

func New(addr, gwAddr string, senders int) (*Net, error) {
	la, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", la)
	if err != nil {
		return nil, err
	}
	gw, err := net.ResolveUDPAddr("udp", gwAddr)
	if err != nil {
		return nil, err
	}

	n := &Net{
		conn: conn, gw: gw,
		In:   make(chan []byte, 8192),
		free: make(chan []byte, 8192),
	}
	n.tune(addr)

	if senders < 1 {
		senders = 1
	}
	for i := 0; i < senders; i++ {
		ch := make(chan []byte, 4096)
		n.outbox = append(n.outbox, ch)
		go n.sender(ch)
	}
	go n.reader()
	return n, nil
}

func (n *Net) reader() {
	buf := make([]byte, 64*1024)
	for {
		c, _, err := n.conn.ReadFromUDP(buf)
		if err != nil || c < 1 {
			continue
		}
		b := n.Buf()
		if c > cap(b) {
			b = make([]byte, c) // пакет крупнее обычного, пул не подходит
		}
		b = b[:c]
		copy(b, buf[:c])
		select {
		case n.In <- b:
		default: // игра не успевает разбирать, лишнее выбрасываем
		}
	}
}

func (n *Net) sender(ch chan []byte) {
	for buf := range ch {
		n.conn.WriteToUDP(buf, n.gw)
		select {
		case n.free <- buf[:0]:
		default:
		}
	}
}

// Буфер пула с запасом над MaxPacket: обычный пакет всегда влезает.
const bufSize = 2048

// Buf даёт буфер из пула, чтобы не выделять память каждый тик.
func (n *Net) Buf() []byte {
	select {
	case b := <-n.free:
		return b[:cap(b)]
	default:
		return make([]byte, bufSize)
	}
}

func (n *Net) Release(b []byte) {
	select {
	case n.free <- b[:0]:
	default:
	}
}

// Send кладёт готовый пакет в очередь. key держит пакеты одного
// игрока у одного отправщика: снапшоты — дельты, переставлять нельзя.
func (n *Net) Send(key uint32, buf []byte) bool {
	ch := n.outbox[int(key)%len(n.outbox)]
	select {
	case ch <- buf:
		return true
	default:
		n.Dropped++
		return false
	}
}

// Хаб шлёт снапшоты всплеском: сотни пакетов за доли миллисекунды.
// Буфер сокета по умолчанию такой всплеск не вмещает.
func (n *Net) tune(name string) {
	sizes := []int{8 << 20, 6 << 20, 4 << 20, 2 << 20, 1 << 20, 512 << 10}
	for _, s := range sizes {
		if n.conn.SetReadBuffer(s) == nil {
			break
		}
	}
	for _, s := range sizes {
		if n.conn.SetWriteBuffer(s) == nil {
			break
		}
	}
	log.Printf("сеть %s: буфер чтения %d КБ", name, n.readBuf()/1024)
}

func (n *Net) readBuf() int {
	rc, err := n.conn.SyscallConn()
	if err != nil {
		return 0
	}
	var size int
	rc.Control(func(fd uintptr) {
		size, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	})
	if runtime.GOOS == "linux" {
		size /= 2 // Linux показывает вдвое больше выделенного
	}
	return size
}
