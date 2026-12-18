// Компоненты: только данные, без логики. Это компоненты Ark.
package component

import "github.com/mlange-42/ark/ecs"

// Position — где сущность сейчас.
type Position struct {
	X, Z float32
}

// Movement — куда она идёт. Version растёт только при реальном сдвиге:
// по ней снапшот понимает, надо ли вообще про неё говорить.
type Movement struct {
	MX, MZ  float32
	Version uint32
}

// WorldObject — то, что видно снаружи.
// Сущность лежит прямо здесь: при обходе колонок её иначе не достать,
// EntityAt считает индекс по всему запросу, а не по таблице.
type WorldObject struct {
	Entity   ecs.Entity
	ObjectID uint32
	Ghost    bool  // пришёл с соседнего хаба, логики у него тут нет
	Owner    uint8 // чей призрак: убираем только тех, про кого молчит их же хаб
}

// Client — связь с игроком за сущностью.
type Client struct {
	Seq         uint32 // последний обработанный ввод
	SentVersion uint32 // своя версия на момент последней отправки
	SentTick    uint32 // когда последний раз что-то отправляли
}

// Known — что мы этому игроку уже отправили про соседей.
// Таблица с открытой адресацией по номеру сущности: обычная карта
// на этом месте стоила бы половину тика.
type Known struct {
	slots []slot
	count int
}

type slot struct {
	key      uint32 // ecs.Entity.ID() + 1, ноль значит «пусто»
	objectID uint32 // чтобы сообщить о пропаже, когда сущности уже нет
	version  uint32
	lastSent uint32
	seen     uint32 // тик, когда сосед был в поле зрения
}

const knownCap = 256 // соседей у одного игрока сильно меньше

func (k *Known) Reset() {
	if k.slots == nil {
		k.slots = make([]slot, knownCap)
	}
	clear(k.slots)
	k.count = 0
}

func (k *Known) find(key uint32) int {
	if k.slots == nil {
		k.Reset()
	}
	mask := uint32(len(k.slots) - 1)
	for i := key & mask; ; i = (i + 1) & mask {
		s := k.slots[i].key
		if s == 0 || s == key+1 {
			return int(i)
		}
	}
}

// Get возвращает, что мы знаем про соседа, и знаем ли вообще.
func (k *Known) Get(key uint32) (objectID, version, lastSent uint32, ok bool) {
	s := k.slots[k.find(key)]
	return s.objectID, s.version, s.lastSent, s.key != 0
}

func (k *Known) Set(key, objectID, version, tick uint32) {
	i := k.find(key)
	if k.slots[i].key == 0 {
		k.count++
	}
	k.slots[i] = slot{key: key + 1, objectID: objectID,
		version: version, lastSent: tick, seen: tick}
}

// Touch отмечает, что сосед всё ещё виден, даже если про него промолчали.
func (k *Known) Touch(key, tick uint32) {
	i := k.find(key)
	if k.slots[i].key != 0 {
		k.slots[i].seen = tick
	}
}

func (k *Known) Delete(key uint32) {
	i := k.find(key)
	if k.slots[i].key == 0 {
		return
	}
	k.slots[i] = slot{}
	k.count--
	// После удаления цепочку надо пересобрать, иначе соседние записи потеряются.
	mask := uint32(len(k.slots) - 1)
	for j := (uint32(i) + 1) & mask; k.slots[j].key != 0; j = (j + 1) & mask {
		s := k.slots[j]
		k.slots[j] = slot{}
		k.count--
		k.reinsert(s)
	}
}

func (k *Known) reinsert(s slot) {
	i := k.find(s.key - 1)
	if k.slots[i].key == 0 {
		k.count++
	}
	k.slots[i] = s
}

// GoneEntry — тот, кого знали, но в этом тике не видели.
type GoneEntry struct {
	Key      uint32
	ObjectID uint32
}

func (k *Known) Gone(tick uint32, out []GoneEntry) []GoneEntry {
	for _, s := range k.slots {
		if s.key != 0 && s.seen != tick {
			out = append(out, GoneEntry{Key: s.key - 1, ObjectID: s.objectID})
		}
	}
	return out
}
