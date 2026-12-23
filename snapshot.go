package main

import (
	"errors"
	"net/netip"
	p "snake/protocol"
)

func (c config) wire() *p.GameConfig {
	return &p.GameConfig{Width: ptr(int32(c.Width)), Height: ptr(int32(c.Height)), FoodStatic: ptr(int32(c.Food)), StateDelayMs: ptr(int32(c.Delay))}
}
func settings(c *p.GameConfig) config {
	return config{int(c.GetWidth()), int(c.GetHeight()), int(c.GetFoodStatic()), int(c.GetStateDelayMs())}
}
func (b *board) roster(self int32) *p.GamePlayers {
	r := &p.GamePlayers{}
	for _, q := range b.Players {
		v := &p.GamePlayer{Name: &q.Name, Id: &q.ID, Role: &q.Role, Score: &q.Score, Status: &q.Status}
		if q.Type != 0 {
			v.Type = &q.Type
		}
		if q.ID != self {
			v.IpAddress = ptr(q.Addr.Addr().String())
			v.Port = ptr(int32(q.Addr.Port()))
		}
		r.Players = append(r.Players, v)
	}
	return r
}
func coord(c cell) *p.GameState_Coord {
	v := &p.GameState_Coord{}
	if c.X != 0 {
		v.X = ptr(int32(c.X))
	}
	if c.Y != 0 {
		v.Y = ptr(int32(c.Y))
	}
	return v
}
func (b *board) snapshot(self int32) *p.GameState {
	s := &p.GameState{StateOrder: ptr(b.Order), NextPlayerId: ptr(b.Next), Players: b.roster(self)}
	for c := range b.FoodCells {
		s.Foods = append(s.Foods, coord(c))
	}
	for _, q := range b.Players {
		if len(q.Body) == 0 {
			continue
		}
		v := &p.GameState_Snake{PlayerId: &q.ID, HeadDirection: &q.Dir, Points: []*p.GameState_Coord{coord(q.Body[0])}}
		var prev, run cell
		for i := 1; i < len(q.Body); i++ {
			var step cell
			for _, d := range steps[1:] {
				if b.shift(q.Body[i-1], d.X, d.Y) == q.Body[i] {
					step = d
					break
				}
			}
			if i > 1 && step != prev {
				v.Points = append(v.Points, coord(run))
				run = cell{}
			}
			run.X += step.X
			run.Y += step.Y
			prev = step
		}
		v.Points = append(v.Points, coord(run))
		s.Snakes = append(s.Snakes, v)
	}
	return s
}
func roster(r *p.GamePlayers, a netip.AddrPort) (map[int32]*player, int32, bool) {
	players := map[int32]*player{}
	seen := map[netip.AddrPort]bool{}
	var master int32
	dep, live := 0, 0
	if r == nil || len(r.Players) > 6 {
		return nil, 0, false
	}
	for _, v := range r.Players {
		q := &player{ID: v.GetId(), Name: v.GetName(), Score: v.GetScore(), Role: v.GetRole(), Status: v.GetStatus(), Type: v.GetType(), steer: -1, statusSeq: -1}
		if !nameOK(q.Name, 24) || q.ID <= 0 || players[q.ID] != nil || q.Score < 0 || q.Status < 0 || q.Status > 1 || q.Type < 0 || q.Type > 1 || q.Role < 0 || q.Role > 2 {
			return nil, 0, false
		}
		if q.Status == 0 {
			live++
		}
		if q.Role == p.NodeRole_MASTER {
			if master != 0 || v.IpAddress != nil || v.Port != nil {
				return nil, 0, false
			}
			master = q.ID
			q.Addr = a
		} else {
			ip, err := netip.ParseAddr(v.GetIpAddress())
			if err != nil || !ip.Is4() || v.GetPort() < 1 || v.GetPort() > 65535 {
				return nil, 0, false
			}
			q.Addr = netip.AddrPortFrom(ip, uint16(v.GetPort()))
			if q.Role == p.NodeRole_DEPUTY {
				dep++
			}
		}
		if seen[q.Addr] {
			return nil, 0, false
		}
		seen[q.Addr] = true
		players[q.ID] = q
	}
	return players, master, master > 0 && live <= 4 && (len(players) == 1 || dep == 1)
}

var invalid = errors.New("Некорректное состояние игры")

func restore(c config, s *p.GameState, a netip.AddrPort, mid int32) (*board, error) {
	b := empty(c)
	ps, m, ok := roster(s.GetPlayers(), a)
	if !ok || !c.valid() || m != mid || s.GetStateOrder() < 0 || len(s.Snakes) > 4 || len(s.Foods) > c.Food+4 {
		return nil, invalid
	}
	b.Players = ps
	b.Next = s.GetNextPlayerId()
	b.Order = s.GetStateOrder()
	used := map[cell]bool{}
	inside := func(v cell) bool { return v.X >= 0 && v.X < c.Width && v.Y >= 0 && v.Y < c.Height }
	for _, v := range s.Foods {
		pt := cell{int(v.GetX()), int(v.GetY())}
		if !inside(pt) || used[pt] {
			return nil, invalid
		}
		used[pt] = true
		b.FoodCells[pt] = true
	}
	for _, v := range s.Snakes {
		q := ps[v.GetPlayerId()]
		if q == nil || q.Status != 0 || len(q.Body) > 0 || !direction(v.GetHeadDirection()) || len(v.Points) < 2 {
			return nil, invalid
		}
		q.Dir = v.GetHeadDirection()
		h := cell{int(v.Points[0].GetX()), int(v.Points[0].GetY())}
		if !inside(h) || used[h] {
			return nil, invalid
		}
		used[h] = true
		q.Body = []cell{h}
		for _, pt := range v.Points[1:] {
			x, y := int(pt.GetX()), int(pt.GetY())
			if (x == 0) == (y == 0) || x > 31 || x < -31 || y > 31 || y < -31 {
				return nil, invalid
			}
			dx, dy := sign(x), sign(y)
			for x != 0 || y != 0 {
				h = b.shift(h, dx, dy)
				if used[h] || len(q.Body) == 32 {
					return nil, invalid
				}
				used[h] = true
				q.Body = append(q.Body, h)
				x -= dx
				y -= dy
			}
		}
		if b.move(q.Body[1], q.Dir) != q.Body[0] {
			return nil, invalid
		}
	}
	for _, q := range ps {
		if q.ID >= b.Next || (q.Status == 0) != (len(q.Body) > 0) {
			return nil, invalid
		}
	}
	if len(b.FoodCells) < c.Food+b.live() {
		return nil, invalid
	}
	return b, nil
}
func sign(v int) int {
	if v < 0 {
		return -1
	}
	if v > 0 {
		return 1
	}
	return 0
}
