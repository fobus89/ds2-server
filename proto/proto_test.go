package proto

import "testing"

// Предельный снапшот обязан влезать в датаграмму.
// Считаем так же, как Snapshot.one, и проверяем, что потолок не задет.
func TestSnapshotFits(t *testing.T) {
	const head = 1 + 4 + 4 + 4 + 2 + 2 + EntitySize
	room := MaxPacket - head
	maxIDs := room / 4 / 4
	maxCands := (room - 4*maxIDs) / EntitySize

	b := Buf{Max: MaxPacket}
	b.U8(GSnap)
	b.U32(1)
	b.U32(1)
	b.U32(1)
	b.U16(uint16(maxCands + 1))
	for i := 0; i <= maxCands; i++ {
		b.Entity(Entity{ID: uint32(i)})
	}
	b.U16(uint16(maxIDs))
	for i := 0; i < maxIDs; i++ {
		b.U32(uint32(i))
	}
	if b.Over {
		t.Fatalf("снапшот не влез: %d соседей и %d пропавших", maxCands, maxIDs)
	}
	if len(b.B) > MaxPacket {
		t.Fatalf("пакет %d байт, потолок %d", len(b.B), MaxPacket)
	}
}

// Кусок приграничной полосы: тот же расчёт, что в border.go.
func TestBorderChunkFits(t *testing.T) {
	const chunk = (MaxPacket - 5) / EntityVSize
	b := Buf{Max: MaxPacket}
	b.U8(GBorder)
	b.U8(0)
	b.U8(1)
	b.U16(chunk)
	for i := 0; i < chunk; i++ {
		b.EntityV(EntityV{ID: uint32(i)})
	}
	if b.Over || len(b.B) > MaxPacket {
		t.Fatalf("кусок полосы %d байт при %d призраках, потолок %d", len(b.B), chunk, MaxPacket)
	}
}

// Сверх потолка не пишем ничего, и половину сущности тоже.
func TestBufStopsAtMax(t *testing.T) {
	b := Buf{Max: 10}
	b.U32(1)
	b.U32(2)
	b.Entity(Entity{ID: 3}) // 13 байт не влезут в оставшиеся 2
	if !b.Over {
		t.Fatal("перебор не замечен")
	}
	if len(b.B) != 8 {
		t.Fatalf("записано %d байт, ждали 8", len(b.B))
	}
}
