package main

import (
	"log"
	"mmo/hub/net"
	"mmo/hub/system"
	"mmo/hub/world"
	"time"
)

// Раз в секунду печатаем, во что обошёлся тик.
// Бюджет одного тика при 30 в секунду — 33 мс.
type stats struct {
	hub   uint8
	from  time.Time
	ticks int
	sum   time.Duration
	max   time.Duration
}

func (s *stats) add(d time.Duration, w *world.World, snap *system.Snapshot, n *net.Net) {
	s.ticks++
	s.sum += d
	if d > s.max {
		s.max = d
	}
	if time.Since(s.from) < time.Second {
		return
	}

	perPkt := 0.0
	if snap.Packets > 0 {
		perPkt = float64(snap.Entities) / float64(snap.Packets)
	}
	log.Printf("хаб %d: тиков/с=%d тик сред=%.2f мс макс=%.2f мс сущностей=%d пакетов=%d пропущено=%d сущностей/пакет=%.1f обрезано=%d выброшено=%d перебор=%d",
		s.hub, s.ticks,
		float64((s.sum/time.Duration(s.ticks)).Microseconds())/1000,
		float64(s.max.Microseconds())/1000,
		w.Count(),
		snap.Packets/s.ticks, snap.Skipped/s.ticks,
		perPkt, snap.Clipped, n.Dropped, snap.Overflow)

	s.from, s.ticks, s.sum, s.max = time.Now(), 0, 0, 0
	snap.Packets, snap.Skipped, snap.Entities, snap.Clipped, snap.Overflow = 0, 0, 0, 0, 0
	n.Dropped = 0
}
