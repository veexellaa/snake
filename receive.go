package main

import (
	"fmt"
	p "snake/protocol"
	"time"
)

func (n *node) receive(v packet) {
	m, a := v.m, v.a
	if ann := m.GetAnnouncement(); ann != nil {
		for _, g := range ann.Games {
			c := settings(g.Config)
			_, id, ok := roster(g.Players, a)
			if !ok || !nameOK(g.GetGameName(), 32) || !c.valid() {
				continue
			}
			k := gameKey{g.GetGameName(), a}
			if len(n.games) >= 512 {
				if _, ok := n.games[k]; !ok {
					continue
				}
			}
			n.games[k] = listing{k, c, g.GetCanJoin(), len(g.Players.Players), time.Now(), id}
			if k.Name == n.name && !n.search.IsZero() && a != n.host {
				n.host = a
				n.master = id
				n.search = time.Time{}
				n.start = time.Now()
				n.early = nil
				n.cfg = c
				n.join.ReceiverId = ptr(id)
				n.emit(a, n.join, true)
			}
			if k.Name == n.name && a == n.host && !n.cfg.valid() {
				n.cfg = c
				n.applyEarly()
			}
		}
		return
	}
	if m.GetDiscover() != nil {
		if n.leader() {
			n.announce(a)
		}
		return
	}
	if n.name == "" || m.GetGameName() != n.name {
		return
	}
	seq := m.GetMsgSeq()
	sid, rid := m.GetSenderId(), m.GetReceiverId()
	if m.GetAck() != nil {
		q := n.pending[a][seq]
		if q == nil {
			return
		}
		j := q.m.GetJoin() != nil
		if j {
			if sid <= 0 || rid <= 0 || a != n.host || (n.master != 0 && sid != n.master) || (n.early != nil && rid != n.early.GetReceiverId()) {
				return
			}
			n.id = rid
			n.master = sid
			n.join = nil
			n.heard[a] = time.Now()
			n.applyEarly()
		} else if sid != q.m.GetReceiverId() || rid != q.m.GetSenderId() {
			return
		}
		delete(n.pending[a], seq)
		if _, ok := n.heard[a]; ok {
			n.heard[a] = time.Now()
		}
		if !n.leaving.IsZero() && seq == n.transfer {
			if q.m.GetState() != nil && n.deputy() != nil {
				n.transfer = n.notify(n.deputy(), p.NodeRole_NORMAL.Enum(), p.NodeRole_MASTER.Enum(), n.b.Order+1)
			} else {
				n.reset("")
			}
		}
		return
	}
	w := n.windows[a]
	if w != nil {
		if seq < w.high-1023 {
			return
		}
		if cached, ok := w.replies[seq]; ok {
			if cached.sender == sid && cached.receiver == rid {
				n.emit(a, cached.m, false)
				if _, ok := n.heard[a]; ok {
					n.heard[a] = time.Now()
				}
			}
			return
		}
	}
	var r *p.GameMessage
	changed, publish, promote := false, false, false
	if n.leader() {
		var q *player
		for _, u := range n.b.Players {
			if u.ID != n.id && u.Addr == a {
				q = u
				break
			}
		}
		if j := m.GetJoin(); j != nil {
			if m.SenderId != nil || m.ReceiverId != nil && rid != n.id || j.GetGameName() != n.name || !nameOK(j.GetPlayerName(), 24) || j.GetRequestedStatus() < 0 || j.GetRequestedStatus() > 1 || j.GetPlayerType() < 0 || j.GetPlayerType() > 1 {
				return
			}
			if w == nil && len(n.windows) >= 128 && q == nil {
				return
			}
			if q == nil {
				var err error
				if !n.leaving.IsZero() {
					err = full
				} else {
					q, err = n.b.add(j.GetPlayerName(), j.GetRequestedStatus(), j.GetPlayerType(), a)
				}
				if err != nil {
					r = n.errReply(m, 0, err)
				} else {
					changed = true
					n.heard[a] = time.Now()
					n.roles()
				}
			}
			if q != nil {
				r = n.ack(m, q.ID)
				publish = true
			}
		} else {
			if q == nil || sid != q.ID || rid != n.id {
				return
			}
			r = n.ack(m, sid)
			switch {
			case m.GetPing() != nil:
			case m.GetSteer() != nil:
				if !direction(m.GetSteer().GetDirection()) {
					return
				}
				n.b.steer(q, m.GetSteer().GetDirection(), seq)
			case m.GetPlayerStatusChange() != nil:
				s := m.GetPlayerStatusChange().GetStatus()
				if s < 0 || s > 1 {
					return
				}
				publish = true
				if seq > q.statusSeq {
					q.statusSeq = seq
					if q.Status != s {
						if err := n.b.status(q, s); err != nil {
							r = n.errReply(m, sid, err)
						} else {
							changed = true
							n.b.fill()
						}
					}
				}
			case m.GetLeave() != nil:
				n.remove(q.ID)
			default:
				return
			}
		}
	} else {
		d := n.deputy()
		candidate := d != nil && a != n.host && a == d.Addr && sid == d.ID && rid == n.id && d.ID != n.id
		if a != n.host && !candidate {
			return
		}
		if a == n.host && n.master != 0 && sid != n.master {
			return
		}
		if sid <= 0 || n.id != 0 && rid != n.id || n.id == 0 && rid <= 0 && m.GetError() == nil {
			return
		}
		r = n.ack(m, sid)
		if n.id == 0 && rid > 0 {
			r.SenderId = ptr(rid)
		}
		switch {
		case m.GetState() != nil:
			s := m.GetState().State
			ps, master, ok := roster(s.Players, a)
			if !ok || master != sid || ps[rid] == nil || rid == sid || s.GetStateOrder() < 0 {
				return
			}
			if n.id == 0 && n.early != nil && rid != n.early.GetReceiverId() {
				return
			}
			if candidate && (n.b == nil || s.GetStateOrder() <= n.b.Order) {
				return
			}
			if n.cfg.valid() {
				b, e := restore(n.cfg, s, a, sid)
				if e != nil {
					return
				}
				if candidate {
					n.switchTo(d)
				}
				if n.id != 0 {
					if (n.b == nil || b.Order > n.b.Order) && b.Order >= n.roleOrder {
						n.b = b
						if b.Order >= n.roleOrder {
							n.roleOrder = b.Order
						}
					}
				} else {
					n.buffer(m)
				}
			} else {
				n.buffer(m)
			}
		case m.GetNodeRoleChange() != nil:
			v := m.GetNodeRoleChange()
			if n.b == nil || v.GetStateOrder() < 0 || (v.SenderRole == nil && v.ReceiverRole == nil) {
				return
			}
			if candidate {
				if v.GetSenderRole() != p.NodeRole_MASTER || v.GetStateOrder() < n.b.Order {
					return
				}
				n.switchTo(d)
			} else if v.GetStateOrder() > n.b.Order && v.GetStateOrder() > n.roleOrder {
				if v.GetReceiverRole() == p.NodeRole_MASTER && v.GetSenderRole() == p.NodeRole_NORMAL && d != nil && d.ID == n.id {
					promote = true
				} else if v.GetReceiverRole() == p.NodeRole_DEPUTY {
					n.b.Players[n.id].Role = p.NodeRole_DEPUTY
				} else {
					return
				}
				n.roleOrder = v.GetStateOrder()
			}
		case m.GetPing() != nil:
			if candidate {
				return
			}
		case m.GetError() != nil:
			e := m.GetError()
			if candidate || !nameOK(e.GetErrorMessage(), 128) {
				return
			}
			q := n.pending[a][e.GetRequestSeq()]
			if q != nil && (q.m.GetJoin() != nil || q.m.GetPlayerStatusChange() != nil) {
				delete(n.pending[a], e.GetRequestSeq())
				if q.m.GetJoin() != nil {
					n.emit(a, r, false)
					n.reset(e.GetErrorMessage())
					return
				}
				n.notice = e.GetErrorMessage()
			}
		default:
			return
		}
	}
	if r == nil {
		return
	}
	if w == nil {
		w = &window{replies: map[int64]answer{}}
		n.windows[a] = w
	}
	if seq > w.high {
		w.high = seq
		for k := range w.replies {
			if k < seq-1023 {
				delete(w.replies, k)
			}
		}
	}
	w.replies[seq] = answer{r, sid, rid}
	if _, ok := n.heard[a]; ok {
		n.heard[a] = time.Now()
	}
	n.emit(a, r, r.GetError() != nil)
	if publish {
		n.publish(changed)
	}
	if promote {
		n.become()
	}
}
func (n *node) buffer(m *p.GameMessage) {
	if n.early == nil || m.GetState().State.GetStateOrder() > n.early.GetState().State.GetStateOrder() {
		n.early = m
	}
}
func (n *node) applyEarly() {
	if n.id == 0 || !n.cfg.valid() {
		return
	}
	n.start = time.Time{}
	if n.early != nil {
		m := n.early
		n.early = nil
		if m.GetReceiverId() == n.id {
			b, e := restore(n.cfg, m.GetState().State, n.host, n.master)
			if e == nil {
				n.b = b
				n.roleOrder = b.Order
			}
		}
	}
}

type command struct {
	Action, Name, Game, Endpoint string
	Config                       config
	Status                       p.PlayerStatus
	Direction                    p.Direction
}

func (n *node) action(c command) error {
	if c.Action == "create" || c.Action == "join" || c.Action == "remote" {
		if n.name != "" {
			return fmt.Errorf("Сначала выйдите из игры")
		}
		if !nameOK(c.Name, 24) || !nameOK(c.Game, 32) || c.Status < 0 || c.Status > 1 {
			return fmt.Errorf("Проверьте имена и статус")
		}
		if c.Action == "create" {
			if !c.Config.valid() {
				return fmt.Errorf("Недопустимые параметры поля")
			}
			if err := n.begin(); err != nil {
				return err
			}
			n.name = c.Game
			n.cfg = c.Config
			n.b = empty(n.cfg)
			q, e := n.b.add(c.Name, 0, 0, addr{})
			if e != nil {
				n.reset("")
				return e
			}
			q.Role = p.NodeRole_MASTER
			n.id = q.ID
			n.master = q.ID
			n.tickAt = time.Now().Add(n.delay())
			n.announce(group)
			return nil
		}
		a := n.server
		var l listing
		if c.Action == "join" {
			for k, v := range n.games {
				if k.Endpoint.String() == c.Endpoint && k.Name == c.Game {
					l = v
					break
				}
			}
			a = l.Endpoint
		}
		if !a.IsValid() {
			return fmt.Errorf("Адрес игры пока недоступен")
		}
		if err := n.begin(); err != nil {
			return err
		}
		n.name = c.Game
		n.cfg = l.Config
		n.master = l.Master
		n.host = a
		m := n.message(n.master)
		m.Type = &p.GameMessage_Join{Join: &p.GameMessage_JoinMsg{GameName: ptr(c.Game), PlayerName: ptr(c.Name), RequestedStatus: &c.Status}}
		n.join = m
		n.start = time.Now()
		n.emit(a, m, true)
		return nil
	}
	if n.name == "" {
		return fmt.Errorf("Нет активной игры")
	}
	if !n.leaving.IsZero() {
		return nil
	}
	if c.Action == "leave" {
		if n.id == 0 {
			n.reset("")
			return nil
		}
		n.leaving = time.Now()
		if n.leader() {
			d := n.deputy()
			if d == nil {
				n.reset("")
				return nil
			}
			m := n.message(d.ID)
			m.Type = &p.GameMessage_State{State: &p.GameMessage_StateMsg{State: n.b.snapshot(n.id)}}
			n.transfer = m.GetMsgSeq()
			n.emit(d.Addr, m, true)
		} else {
			m := n.message(n.master)
			m.Type = &p.GameMessage_Leave{Leave: &p.GameMessage_LeaveMsg{}}
			n.transfer = m.GetMsgSeq()
			n.emit(n.host, m, true)
		}
		return nil
	}
	if n.b == nil {
		return fmt.Errorf("Ожидание состояния")
	}
	q := n.b.Players[n.id]
	switch c.Action {
	case "invite":
		if !n.leader() || !n.server.IsValid() {
			return fmt.Errorf("Приглашение недоступно")
		}
		n.announce(n.server)
	case "steer":
		if q.Status != 0 || !direction(c.Direction) {
			return nil
		}
		m := n.message(n.master)
		if n.leader() {
			n.b.steer(q, c.Direction, m.GetMsgSeq())
		} else {
			m.Type = &p.GameMessage_Steer{Steer: &p.GameMessage_SteerMsg{Direction: &c.Direction}}
			n.emit(n.host, m, true)
		}
	case "status":
		if !n.leader() {
			for _, v := range n.pending[n.host] {
				if v.m.GetPlayerStatusChange() != nil {
					return fmt.Errorf("Ожидание предыдущей смены статуса")
				}
			}
		}
		if c.Status < 0 || c.Status > 1 {
			return invalid
		}
		if n.leader() {
			if q.Status == c.Status {
				return nil
			}
			if e := n.b.status(q, c.Status); e != nil {
				return e
			}
			n.b.fill()
			n.publish(true)
		} else {
			m := n.message(n.master)
			m.Type = &p.GameMessage_PlayerStatusChange{PlayerStatusChange: &p.GameMessage_PlayerStatusChangeMsg{Status: &c.Status}}
			n.emit(n.host, m, true)
		}
	default:
		return fmt.Errorf("Неизвестная команда")
	}
	return nil
}
