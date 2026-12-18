// Хаб: один процесс, один кусок карты, один игровой цикл.
//
// Устройство повторяет игровой сервер:
//
//	net        — единственное место, где трогаем сокет; с игрой общается очередями
//	command    — разбирают входящий пакет и пишут намерение в компоненты
//	system     — вся логика; каждая система знает только свои компоненты
//	component  — чистые данные, плотными массивами
//	grid       — статический грид: клетка находится делением, поиска нет
//
// Хабы запускает шлюз, руками это делать не нужно. Для отладки можно
// поднять один на весь мир:
//
//	go run ./hub -id 0 -addr 127.0.0.1:7810
package main

import (
	"flag"
	"log"
	"time"

	"mmo/hub/command"
	"mmo/hub/grid"
	"mmo/hub/net"
	"mmo/hub/system"
	"mmo/hub/world"
	"mmo/proto"
)

const (
	tickRate    = 30
	cellSize    = proto.CellSize // равен радиусу обзора: соседи в девяти клетках
	borderStrip = 400.0          // полоса у края куска, которую видно соседям

	// Запас за границей, после которого игрока отдают соседу.
	// За тик игрок проходит MoveSpeed/tickRate, около 5 единиц, так что
	// запас меньше этого ничего не держит: стоящий на черте прыгал бы
	// между хабами каждый тик. 200 — примерно сорок тиков ходьбы.
	handoffPast = 200.0
)

// Update — то, что умеет система. Больше цикл о них ничего не знает.
type Update interface {
	Init()
	Update(dt time.Duration)
}

func main() {
	id := flag.Int("id", 0, "номер хаба")
	addr := flag.String("addr", "127.0.0.1:7810", "свой адрес")
	gwAddr := flag.String("gw", "127.0.0.1:7800", "адрес шлюза")
	senders := flag.Int("senders", 2, "сколько горутин пишут в сокет")
	epoch := flag.Int64("epoch", 0, "начало отсчёта тиков, unix-наносекунды; 0 — с момента запуска")
	flag.Parse()

	// Шлюз — наш родитель; если он умрёт, умрём и мы.
	watchParent()

	n, err := net.New(*addr, *gwAddr, *senders)
	if err != nil {
		log.Fatal(err)
	}

	const capacity = 4096
	// Грид заводим на весь мир, а не на свой кусок: кусок меняется
	// на ходу, а 176 x 256 клеток стоят пары мегабайт.
	g := grid.New(proto.WorldMinX, proto.WorldMinZ,
		proto.WorldMaxX-proto.WorldMinX, proto.WorldMaxZ-proto.WorldMinZ,
		cellSize, capacity)
	w := world.New(capacity, g)

	// Границы куска приходят от шлюза: он один знает, сколько хабов
	// живо и где черты. До первого HBounds ведём весь мир — так хаб,
	// запущенный руками, работает и без шлюза.
	bounds := &system.Bounds{Hub: uint8(*id),
		MinX: proto.WorldMinX, MaxX: proto.WorldMaxX,
		MinZ: proto.WorldMinZ, MaxZ: proto.WorldMaxZ}

	// Команды сами заводят себе мапперы под свои компоненты.
	player := command.NewPlayer(w)
	cmds := command.New(player, command.NewGhost(w, player), command.NewBounds(bounds))

	// Системы по порядку: намерения уже записаны командами.
	move := &system.Move{W: w}
	handoff := &system.Handoff{W: w, N: n, B: bounds, Past: handoffPast}
	snap := &system.Snapshot{W: w, N: n, Rings: 1}
	border := &system.Border{W: w, N: n, B: bounds, Strip: borderStrip}

	systems := []Update{move, handoff, snap, border}
	for _, s := range systems {
		s.Init() // здесь системы заводят свои фильтры Ark
	}

	log.Printf("хаб %d поднялся, %d тиков/с, отправщиков %d, жду границы от шлюза",
		*id, tickRate, *senders)

	// Номер тика считаем от общего начала, а не от своего запуска.
	// Хабы поднимаются в разное время, а клиент по номеру тика
	// выбрасывает опоздавшие снапшоты: у хаба со своим отсчётом
	// все снапшоты выглядели бы опоздавшими навсегда.
	start := time.Now()
	if *epoch > 0 {
		start = time.Unix(0, *epoch)
	}

	st := &stats{hub: uint8(*id), from: time.Now()}
	dt := time.Second / tickRate
	ticker := time.NewTicker(dt)
	defer ticker.Stop()

	for range ticker.C {
		started := time.Now()
		w.Tick = uint32(started.Sub(start) / dt)

		// 1. входящие: команды пишут намерения
		for {
			select {
			case msg := <-n.In:
				cmds.Dispatch(msg)
				n.Release(msg)
				continue
			default:
			}
			break
		}

		// 2. системы по порядку
		for _, s := range systems {
			s.Update(dt)
		}

		st.add(time.Since(started), w, snap, n)
	}
}
