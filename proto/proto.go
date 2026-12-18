// Общий формат сообщений для шлюза, хабов и клиента.
// Всё little-endian, всё поверх UDP.
package proto

import (
	"encoding/binary"
	"math"
)

// Клиент -> шлюз
const (
	CHello = 1 // [1]
	CInput = 2 // [2][seq u32][mx f32][mz f32][buttons u8]
	CBye   = 3 // [3]
)

// Шлюз -> клиент
const (
	SWelcome = 1 // [1][id u32]
	// Снапшот теперь дельта: только то, что изменилось, плюс список пропавших.
	// Кого нет ни там, ни там — не изменился, клиент оставляет как есть.
	SSnapshot = 2 // [2][tick u32][lastSeq u32][hub u8][nUpd u16] + nUpd*Entity + [nDel u16] + nDel*[id u32]
)

// Шлюз -> хаб
const (
	HJoin   = 1 // [1][client u32][x f32][z f32][seq u32]  — вход или передача от соседа
	HInput  = 2 // [2][client u32][seq u32][mx f32][mz f32][buttons u8]
	HLeave  = 3 // [3][client u32]
	HGhosts = 4 // [4][from u8][more u8][count u16] + count * EntityV — чужие из приграничной полосы
	HBounds = 5 // [5][hub u8][minx f32][maxx f32][minz f32][maxz f32] — чей теперь какой кусок карты
)

// Хаб -> шлюз
const (
	GSnap    = 1 // [1][client u32][tick u32][lastSeq u32][count u16] + count * Entity
	GHandoff = 2 // [2][client u32][target u8][x f32][z f32][seq u32]
	GBorder  = 3 // [3][hub u8][more u8][count u16] + count * EntityV
)

// MaxPacket — потолок одной датаграммы. Больше нельзя: пакет
// разрежется на куски по дороге, и потеря любого куска убьёт весь пакет.
// 1400 байт влезают в обычный Ethernet-кадр с запасом на заголовки.
const MaxPacket = 1400

// Мир в единицах Lineage: та же сетка, что в игровом сервере.
// Клетка 2048 — это и радиус обзора, и минимальный кусок хаба:
// кусок уже обзора резать бессмысленно, игрок видит его насквозь,
// и выигрыш съедается призраками с той стороны черты.
const (
	WorldMinX = -131072.0
	WorldMaxX = 229376.0
	WorldMinZ = -262144.0
	WorldMaxZ = 262144.0
	CellSize  = 2048.0
)

const BtnRoll = 1 << 0

// Entity в пакете: [id u32][x f32][z f32][flags u8] = 13 байт.
const EntitySize = 13

const (
	FlagGhost = 1 << 0 // игрок с соседнего хаба, показываем но не трогаем
	FlagSelf  = 1 << 1
)

type Entity struct {
	ID    uint32
	X, Z  float32
	Flags uint8
}

// EntityV — то же самое плюс версия. Ходит только между хабами:
// по версии сосед понимает, двигался призрак или стоит на месте.
// Клиенту версия не нужна, поэтому в снапшоте её нет.
const EntityVSize = 16

type EntityV struct {
	ID      uint32
	X, Z    float32
	Version uint32
}

// ---------- запись ----------

// Buf с потолком: за Max не вылезет, сколько ни пиши.
// Раньше потолка не было, и переросший пакет ронял приёмник.
// Теперь арифметику размера не надо держать в голове: не влезло —
// поле не записано, Over взведён, отправитель это видит.
type Buf struct {
	B    []byte
	Max  int  // потолок датаграммы; 0 — без потолка
	Over bool // хоть одно поле не влезло
}

func (b *Buf) fits(n int) bool {
	if b.Max == 0 {
		return true
	}
	if len(b.B)+n > b.Max {
		b.Over = true
		return false
	}
	return true
}

func (b *Buf) U8(v uint8) {
	if b.fits(1) {
		b.B = append(b.B, v)
	}
}

func (b *Buf) U16(v uint16) {
	if b.fits(2) {
		b.B = binary.LittleEndian.AppendUint16(b.B, v)
	}
}

func (b *Buf) U32(v uint32) {
	if b.fits(4) {
		b.B = binary.LittleEndian.AppendUint32(b.B, v)
	}
}

func (b *Buf) F32(v float32) {
	if b.fits(4) {
		b.B = binary.LittleEndian.AppendUint32(b.B, math.Float32bits(v))
	}
}

func (b *Buf) Entity(e Entity) {
	if !b.fits(EntitySize) {
		return // целиком или никак: полсущности хуже, чем ничего
	}
	b.U32(e.ID)
	b.F32(e.X)
	b.F32(e.Z)
	b.U8(e.Flags)
}

func (b *Buf) EntityV(e EntityV) {
	if !b.fits(EntityVSize) {
		return
	}
	b.U32(e.ID)
	b.F32(e.X)
	b.F32(e.Z)
	b.U32(e.Version)
}

// ---------- чтение ----------

type Rd struct {
	B   []byte
	Pos int
	Err bool
}

func (r *Rd) need(n int) bool {
	if r.Err || r.Pos+n > len(r.B) {
		r.Err = true
		return false
	}
	return true
}

func (r *Rd) U8() uint8 {
	if !r.need(1) {
		return 0
	}
	v := r.B[r.Pos]
	r.Pos++
	return v
}

func (r *Rd) U16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := binary.LittleEndian.Uint16(r.B[r.Pos:])
	r.Pos += 2
	return v
}

func (r *Rd) U32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := binary.LittleEndian.Uint32(r.B[r.Pos:])
	r.Pos += 4
	return v
}

func (r *Rd) F32() float32 { return math.Float32frombits(r.U32()) }

func (r *Rd) Entity() Entity {
	return Entity{ID: r.U32(), X: r.F32(), Z: r.F32(), Flags: r.U8()}
}

func (r *Rd) EntityV() EntityV {
	return EntityV{ID: r.U32(), X: r.F32(), Z: r.F32(), Version: r.U32()}
}
