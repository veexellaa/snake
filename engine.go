package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/netip"
	p "snake/protocol"
	"unicode/utf8"
)

type cell struct{ X, Y int }
type config struct{ Width, Height, Food, Delay int }

func (c config) valid() bool {
	return c.Width >= 10 && c.Width <= 100 && c.Height >= 10 && c.Height <= 100 && c.Food >= 0 && c.Food <= 10 && c.Delay >= 100 && c.Delay <= 3000
}
func nameOK(s string, n int) bool { return len(s) > 0 && len(s) <= n && utf8.ValidString(s) }
func ptr[T any](v T) *T           { return &v }

type player struct {
	ID               int32
	Name             string
	Role             p.NodeRole
	Status           p.PlayerStatus
	Type             p.PlayerType
	Score            int32
	Addr             netip.AddrPort
	Body             []cell
	Dir              p.Direction
	turn             p.Direction
	steer, statusSeq int64
}
type board struct {
	config
	Players     map[int32]*player
	FoodCells   map[cell]bool
	Order, Next int32
}

func empty(c config) *board {
	return &board{config: c, Players: map[int32]*player{}, FoodCells: map[cell]bool{}, Next: 1}
}

var steps = [...]cell{{}, {0, -1}, {0, 1}, {-1, 0}, {1, 0}}

func direction(d p.Direction) bool { return d >= 1 && d <= 4 }
func (b *board) shift(c cell, dx, dy int) cell {
	return cell{(c.X + dx + b.Width) % b.Width, (c.Y + dy + b.Height) % b.Height}
}
func (b *board) move(c cell, d p.Direction) cell { v := steps[d]; return b.shift(c, v.X, v.Y) }
func (b *board) live() int {
	n := 0
	for _, p := range b.Players {
		if len(p.Body) > 0 {
			n++
		}
	}
	return n
}
func (b *board) occupied() map[cell]bool {
	o := map[cell]bool{}
	for _, p := range b.Players {
		for _, c := range p.Body {
			o[c] = true
		}
	}
	return o
}
func (b *board) spawn() ([]cell, p.Direction) {
	if b.live() >= 4 {
		return nil, 0
	}
	o := b.occupied()
	for _, i := range rand.Perm(b.Width * b.Height) {
		h := cell{i % b.Width, i / b.Width}
		if b.FoodCells[h] {
			continue
		}
		clear := true
		for x := -2; x <= 2 && clear; x++ {
			for y := -2; y <= 2; y++ {
				if o[b.shift(h, x, y)] {
					clear = false
					break
				}
			}
		}
		if clear {
			for _, j := range rand.Perm(4) {
				d := p.Direction(j + 1)
				v := steps[d]
				tail := b.shift(h, -v.X, -v.Y)
				if !b.FoodCells[tail] {
					return []cell{h, tail}, d
				}
			}
		}
	}
	return nil, 0
}
func (b *board) fill() {
	need := b.Food + b.live() - len(b.FoodCells)
	if need <= 0 {
		return
	}
	o := b.occupied()
	for _, i := range rand.Perm(b.Width * b.Height) {
		c := cell{i % b.Width, i / b.Width}
		if !o[c] && !b.FoodCells[c] {
			b.FoodCells[c] = true
			need--
			if need == 0 {
				return
			}
		}
	}
}
func (b *board) status(q *player, s p.PlayerStatus) error {
	if s == p.PlayerStatus_PLAYING {
		if len(q.Body) == 0 {
			body, d := b.spawn()
			if body == nil {
				return fmt.Errorf("Нет места для змейки")
			}
			q.Body, q.Dir = body, d
		}
	} else {
		q.Body = nil
	}
	q.Status = s
	q.turn = 0
	return nil
}
func (b *board) add(name string, s p.PlayerStatus, t p.PlayerType, a netip.AddrPort) (*player, error) {
	if len(b.Players) >= 6 || b.Next == math.MaxInt32 {
		return nil, fmt.Errorf("Игра заполнена")
	}
	q := &player{ID: b.Next, Name: name, Type: t, Addr: a, steer: -1, statusSeq: -1}
	if err := b.status(q, s); err != nil {
		return nil, err
	}
	b.Next++
	b.Players[q.ID] = q
	b.fill()
	return q, nil
}
func (b *board) steer(q *player, d p.Direction, seq int64) {
	if len(q.Body) >= 2 && direction(d) && seq > q.steer && b.move(q.Body[0], d) != q.Body[1] {
		q.turn = d
		q.steer = seq
	}
}
func point(q *player) {
	if q.Score < math.MaxInt32 {
		q.Score++
	}
}
func (b *board) tick() {
	eaten := map[cell]bool{}
	dead := map[int32]bool{}
	for _, q := range b.Players {
		if len(q.Body) == 0 {
			continue
		}
		if q.turn != 0 {
			q.Dir = q.turn
			q.turn = 0
		}
		head := b.move(q.Body[0], q.Dir)
		food := b.FoodCells[head]
		if food {
			point(q)
			eaten[head] = true
		}
		if !food || len(q.Body) == 32 {
			q.Body = q.Body[:len(q.Body)-1]
		}
		q.Body = append([]cell{head}, q.Body...)
	}
	for c := range eaten {
		delete(b.FoodCells, c)
	}
	for _, q := range b.Players {
		if len(q.Body) == 0 {
			continue
		}
		for _, other := range b.Players {
			for i, c := range other.Body {
				if c == q.Body[0] && (other != q || i > 0) {
					dead[q.ID] = true
					if other != q {
						point(other)
					}
					break
				}
			}
		}
	}
	for id := range dead {
		b.status(b.Players[id], p.PlayerStatus_VIEWING)
	}
	b.fill()
}
