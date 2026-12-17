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
	SWelcome  = 1 // [1][id u32]
	SSnapshot = 2 // [2][tick u32][lastSeq u32][hub u8][count u16] + count * Entity
)

// Шлюз -> хаб
const (
	HJoin   = 1 // [1][client u32][x f32][z f32][seq u32]  — вход или передача от соседа
	HInput  = 2 // [2][client u32][seq u32][mx f32][mz f32][buttons u8]
	HLeave  = 3 // [3][client u32]
	HGhosts = 4 // [4][count u16] + count * Entity  — чужие из приграничной полосы
)

// Хаб -> шлюз
const (
	GSnap    = 1 // [1][client u32][tick u32][lastSeq u32][count u16] + count * Entity
	GHandoff = 2 // [2][client u32][target u8][x f32][z f32][seq u32]
	GBorder  = 3 // [3][hub u8][count u16] + count * Entity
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

// ---------- запись ----------

type Buf struct{ B []byte }

func (b *Buf) U8(v uint8)   { b.B = append(b.B, v) }
func (b *Buf) U16(v uint16) { b.B = binary.LittleEndian.AppendUint16(b.B, v) }
func (b *Buf) U32(v uint32) { b.B = binary.LittleEndian.AppendUint32(b.B, v) }
func (b *Buf) F32(v float32) {
	b.B = binary.LittleEndian.AppendUint32(b.B, math.Float32bits(v))
}

func (b *Buf) Entity(e Entity) {
	b.U32(e.ID)
	b.F32(e.X)
	b.F32(e.Z)
	b.U8(e.Flags)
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
