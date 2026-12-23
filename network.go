package main

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/net/ipv4"
	"google.golang.org/protobuf/proto"
	"math"
	"net"
	"net/netip"
	p "snake/protocol"
	"sync"
	"time"
)

type addr = netip.AddrPort
type gameKey struct {
	Name     string
	Endpoint addr
}
type listing struct {
	gameKey
	Config  config
	CanJoin bool
	Count   int
	seen    time.Time
	Master  int32
}
type packet struct {
	a         addr
	m         *p.GameMessage
	multicast bool
	source    *net.UDPConn
}
type outbound struct {
	m     *p.GameMessage
	data  []byte
	sent  time.Time
	first time.Time
}
type answer struct {
	m                *p.GameMessage
	sender, receiver int32
}
type window struct {
	high    int64
	replies map[int64]answer
}
type node struct {
	sync.Mutex
	socket, listener                                            *net.UDPConn
	multi                                                       *ipv4.PacketConn
	interfaces                                                  []net.Interface
	inbox                                                       chan packet
	server                                                      addr
	games                                                       map[gameKey]listing
	name, notice                                                string
	id, master                                                  int32
	host                                                        addr
	b                                                           *board
	cfg                                                         config
	seq                                                         int64
	pending                                                     map[addr]map[int64]*outbound
	windows                                                     map[addr]*window
	heard, last                                                 map[addr]time.Time
	tickAt, advert, discover, start, resolveAt, leaving, search time.Time
	readerDone                                                  chan struct{}
	usedSocket                                                  bool
	join                                                        *p.GameMessage
	early                                                       *p.GameMessage
	roleOrder                                                   int32
	transfer                                                    int64
}

var group = netip.MustParseAddrPort("239.192.0.4:9193")

func openNode() (*node, error) {
	s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return nil, err
	}
	n := &node{socket: s, inbox: make(chan packet, 128), multi: ipv4.NewPacketConn(s), games: map[gameKey]listing{}}
	n.reset("")
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&(net.FlagUp|net.FlagMulticast) != net.FlagUp|net.FlagMulticast {
			continue
		}
		as, _ := i.Addrs()
		for _, v := range as {
			ip, _, _ := net.ParseCIDR(v.String())
			if ip.To4() != nil {
				n.interfaces = append(n.interfaces, i)
				break
			}
		}
	}
	for i := range n.interfaces {
		iface := &n.interfaces[i]
		if n.listener == nil {
			n.listener, _ = net.ListenMulticastUDP("udp4", iface, net.UDPAddrFromAddrPort(group))
		} else {
			_ = ipv4.NewPacketConn(n.listener).JoinGroup(iface, net.UDPAddrFromAddrPort(group))
		}
	}
	n.multi.SetMulticastLoopback(true)
	n.startReader()
	if n.listener != nil {
		ipv4.NewPacketConn(n.listener).SetMulticastLoopback(true)
		go n.read(n.listener, true)
	}
	go n.loop()
	go n.resolve()
	return n, nil
}
func (n *node) resolve() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip4", "snakes.ippolitov.me")
		cancel()
		if len(ips) > 0 {
			n.Lock()
			n.server = netip.AddrPortFrom(ips[0].Unmap(), 9193)
			n.Unlock()
		}
		time.Sleep(time.Minute)
	}
}
func (n *node) startReader() {
	s := n.socket
	done := make(chan struct{})
	n.readerDone = done
	go func() { defer close(done); n.read(s, false) }()
}

// Wait for the previous reader before starting another on a fresh endpoint.
func (n *node) begin() error {
	if n.usedSocket {
		s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
		if err != nil {
			return err
		}
		n.socket.Close()
		if n.readerDone != nil {
			<-n.readerDone
		}
		n.socket = s
		n.multi = ipv4.NewPacketConn(s)
		n.multi.SetMulticastLoopback(true)
		n.startReader()
		n.seq = 0
	}
	n.usedSocket = true
	n.reset("")
	return nil
}
func (n *node) read(s *net.UDPConn, multi bool) {
	buf := make([]byte, 1201)
	for {
		k, a, e := s.ReadFromUDPAddrPort(buf)
		if e != nil {
			if errors.Is(e, net.ErrClosed) {
				return
			}
			continue
		}
		if k > 1200 {
			continue
		}
		m := new(p.GameMessage)
		if (proto.UnmarshalOptions{DiscardUnknown: true, RecursionLimit: 24}).Unmarshal(buf[:k], m) != nil || m.GetProtocolVersion() != 2 || m.GetMsgSeq() < 0 || m.Type == nil {
			continue
		}
		if multi && m.GetAnnouncement() == nil {
			continue
		}
		select {
		case n.inbox <- packet{a: a, m: m, multicast: multi, source: s}:
		default:
		}
	}
}
func (n *node) loop() {
	t := time.NewTicker(20 * time.Millisecond)
	for {
		select {
		case v := <-n.inbox:
			n.Lock()
			if v.multicast || v.source == n.socket {
				n.receive(v)
			}
			n.Unlock()
		case now := <-t.C:
			n.Lock()
			n.timers(now)
			n.Unlock()
		}
	}
}
func (n *node) reset(msg string) {
	n.name = ""
	n.notice = msg
	n.b = nil
	n.cfg = config{}
	n.id = 0
	n.master = 0
	n.host = addr{}
	n.early = nil
	n.join = nil
	n.transfer = -1
	n.roleOrder = -1
	n.leaving = time.Time{}
	n.search = time.Time{}
	n.start = time.Time{}
	n.pending = map[addr]map[int64]*outbound{}
	n.windows = map[addr]*window{}
	n.heard = map[addr]time.Time{}
	n.last = map[addr]time.Time{}
}
func (n *node) leader() bool { return n.id > 0 && n.id == n.master }
func (n *node) message(to int32) *p.GameMessage {
	if n.seq == math.MaxInt64 {
		n.reset("Исчерпан счётчик сообщений")
		return &p.GameMessage{}
	}
	m := &p.GameMessage{ProtocolVersion: ptr(uint32(2)), MsgSeq: ptr(n.seq)}
	n.seq++
	if n.name != "" {
		m.GameName = ptr(n.name)
	}
	if n.id != 0 {
		m.SenderId = ptr(n.id)
	}
	if to != 0 {
		m.ReceiverId = ptr(to)
	}
	return m
}
func (n *node) emit(a addr, m *p.GameMessage, reliable bool) {
	if !a.IsValid() {
		return
	}
	data, e := proto.Marshal(m)
	if e != nil || len(data) > 1200 {
		n.reset("Ошибка кодирования или превышен лимит UDP-пакета")
		return
	}
	if a == group {
		for i := range n.interfaces {
			if n.multi.SetMulticastInterface(&n.interfaces[i]) == nil {
				n.socket.WriteToUDPAddrPort(data, a)
			}
		}
		return
	}
	now := time.Now()
	if reliable {
		q := n.pending[a]
		if q == nil {
			q = map[int64]*outbound{}
			n.pending[a] = q
		}
		for seq, v := range q {
			if m.GetMsgSeq()-seq >= 1024 || m.GetState() != nil && v.m.GetState() != nil || m.GetSteer() != nil && v.m.GetSteer() != nil {
				delete(q, seq)
			}
		}
		if len(q) >= 63 {
			for seq, v := range q {
				if v.m.GetPing() != nil {
					delete(q, seq)
					break
				}
			}
		}
		if len(q) >= 64 {
			n.notice = "Очередь сообщений заполнена"
			return
		}
		q[m.GetMsgSeq()] = &outbound{proto.Clone(m).(*p.GameMessage), data, now, now}
	}
	n.socket.WriteToUDPAddrPort(data, a)
	if _, ok := n.heard[a]; ok {
		n.last[a] = now
	}
}
func (n *node) ack(m *p.GameMessage, to int32) *p.GameMessage {
	r := &p.GameMessage{ProtocolVersion: ptr(uint32(2)), MsgSeq: m.MsgSeq, GameName: m.GameName}
	if n.id > 0 {
		r.SenderId = ptr(n.id)
	}
	if to > 0 {
		r.ReceiverId = ptr(to)
	}

	r.Type = &p.GameMessage_Ack{Ack: &p.GameMessage_AckMsg{}}
	return r
}
func (n *node) errReply(m *p.GameMessage, to int32, e error) *p.GameMessage {
	r := n.message(to)
	r.Type = &p.GameMessage_Error{Error: &p.GameMessage_ErrorMsg{ErrorMessage: ptr(e.Error()), RequestSeq: m.MsgSeq}}
	return r
}
func (n *node) announce(a addr) {
	if !n.leader() {
		return
	}
	b := n.b
	body, _ := b.spawn()
	g := &p.GameAnnouncement{GameName: ptr(n.name), Config: b.config.wire(), Players: b.roster(n.id), CanJoin: ptr(len(body) > 0 && len(b.Players) < 6 && b.Next < math.MaxInt32)}
	m := n.message(0)
	m.GameName = nil
	m.SenderId = nil
	m.Type = &p.GameMessage_Announcement{Announcement: &p.GameMessage_AnnouncementMsg{Games: []*p.GameAnnouncement{g}}}
	n.emit(a, m, false)
}
func (n *node) probe(a addr) {
	m := n.message(0)
	m.GameName = nil
	m.SenderId = nil
	m.Type = &p.GameMessage_Discover{Discover: &p.GameMessage_DiscoverMsg{}}
	n.emit(a, m, false)
}
func (n *node) publish(change bool) {
	b := n.b
	if change {
		if b.Order == math.MaxInt32 {
			n.reset("Исчерпан счётчик состояний")
			return
		}
		b.Order++
	}
	s := b.snapshot(n.id)
	for _, q := range b.Players {
		if q.ID != n.id {
			m := n.message(q.ID)
			m.Type = &p.GameMessage_State{State: &p.GameMessage_StateMsg{State: s}}
			n.emit(q.Addr, m, true)
		}
	}
}
func (n *node) deputy() *player {
	if n.b != nil {
		for _, q := range n.b.Players {
			if q.Role == p.NodeRole_DEPUTY {
				return q
			}
		}
	}
	return nil
}
func (n *node) roles() {
	if n.deputy() != nil {
		return
	}
	for _, q := range n.b.Players {
		if q.ID != n.id {
			q.Role = p.NodeRole_DEPUTY
			n.notify(q, nil, q.Role.Enum(), n.b.Order+1)
			return
		}
	}
}
func (n *node) notify(q *player, s, r *p.NodeRole, order int32) int64 {
	m := n.message(q.ID)
	m.Type = &p.GameMessage_NodeRoleChange{NodeRoleChange: &p.GameMessage_NodeRoleChangeMsg{SenderRole: s, ReceiverRole: r, StateOrder: ptr(order)}}
	n.emit(q.Addr, m, true)
	return m.GetMsgSeq()
}
func (n *node) remove(id int32) {
	q := n.b.Players[id]
	delete(n.b.Players, id)
	delete(n.heard, q.Addr)
	delete(n.last, q.Addr)
	delete(n.pending, q.Addr)
	n.roles()
	n.b.fill()
	n.publish(true)
}
func (n *node) become() {
	old := n.master
	n.master = n.id
	n.b.Players[n.id].Role = p.NodeRole_MASTER
	n.b.Players[n.id].Addr = addr{}
	for _, q := range n.b.Players {
		if q.ID != n.id && q.ID != old {
			n.heard[q.Addr] = time.Now()
		}
	}
	n.remove(old)
	if n.b == nil {
		return
	}
	for _, q := range n.b.Players {
		if q.ID != n.id {
			n.notify(q, p.NodeRole_MASTER.Enum(), q.Role.Enum(), n.b.Order)
		}
	}
	n.tickAt = time.Now().Add(n.delay())
	n.announce(group)
}
func (n *node) delay() time.Duration { return time.Duration(n.cfg.Delay) * time.Millisecond }
func (n *node) switchTo(q *player) {
	old := n.host
	if old == q.Addr {
		return
	}
	delete(n.windows, old)
	delete(n.last, old)
	n.host = q.Addr
	n.master = q.ID
	n.heard[n.host] = time.Now()
	delete(n.heard, old)
	out := n.pending[old]
	delete(n.pending, old)
	for _, v := range out {
		v.m.ReceiverId = ptr(q.ID)
		n.emit(n.host, v.m, true)
	}
}
func (n *node) timers(now time.Time) {
	for k, v := range n.games {
		if now.Sub(v.seen) >= 3*time.Second {
			delete(n.games, k)
		}
	}
	if n.name == "" {
		if now.Sub(n.discover) >= time.Second {
			n.probe(n.server)
			n.discover = now
		}
		return
	}
	if !n.leaving.IsZero() && now.Sub(n.leaving) >= time.Second {
		n.reset("")
		return
	}
	if !n.search.IsZero() {
		if now.Sub(n.discover) >= time.Second {
			n.probe(n.server)
			n.discover = now
		}
		if now.Sub(n.search) >= 3*time.Second {
			n.reset("Новый ведущий не найден")
		}
		return
	}
	if !n.start.IsZero() && now.Sub(n.start) >= 5*time.Second {
		n.reset("Истекло время подключения")
		return
	}
	if n.join != nil && n.id == 0 && now.Sub(n.start) >= time.Second && n.cfg.valid() {
		n.search = now
		delete(n.pending, n.host)
		return
	}
	if n.id != 0 && !n.cfg.valid() && now.Sub(n.resolveAt) >= 500*time.Millisecond {
		n.probe(n.host)
		n.resolveAt = now
	}
	for a, q := range n.pending {
		for seq, v := range q {
			// A refused join has no registered peer or heartbeat timer.
			// Retain its cached reply for duplicates, but stop active retries.
			if _, registered := n.heard[a]; !registered && v.m.GetError() != nil && now.Sub(v.first) >= time.Second {
				delete(q, seq)
				continue
			}
			if now.Sub(v.sent) >= 100*time.Millisecond {
				n.socket.WriteToUDPAddrPort(v.data, a)
				v.sent = now
				if _, ok := n.heard[a]; ok {
					n.last[a] = now
				}
			}
		}
	}
	for a, t := range n.heard {
		if now.Sub(t) >= time.Second {
			if n.leader() {
				for _, q := range n.b.Players {
					if q.Addr == a {
						n.remove(q.ID)
						break
					}
				}
			} else {
				d := n.deputy()
				if d == nil || d.ID == n.master {
					n.reset("Потеряна связь с ведущим")
					return
				}
				if d.ID == n.id {
					n.become()
				} else {
					n.switchTo(d)
				}
			}
			return
		}
		if now.Sub(n.last[a]) >= 100*time.Millisecond {
			to := n.master
			if n.leader() {
				for _, q := range n.b.Players {
					if q.Addr == a {
						to = q.ID
						break
					}
				}
			}
			m := n.message(to)
			m.Type = &p.GameMessage_Ping{Ping: &p.GameMessage_PingMsg{}}
			n.emit(a, m, true)
		}
	}
	if n.leader() {
		if now.Sub(n.advert) >= time.Second {
			n.announce(group)
			n.advert = now
		}
		if !now.Before(n.tickAt) && n.leaving.IsZero() {
			n.b.tick()
			n.publish(true)
			n.tickAt = n.tickAt.Add(n.delay())
			if n.tickAt.Before(now) {
				n.tickAt = now.Add(n.delay())
			}
		}
	}
}

var full = fmt.Errorf("Игра завершается")
