package main

import (
	"google.golang.org/protobuf/proto"
	"math"
	"net"
	"net/netip"
	p "snake/protocol"
	"strings"
	"testing"
	"time"
)

func TestSimultaneousFoodCollision(t *testing.T) {
	b := empty(config{10, 10, 0, 100})
	for id, d := range []p.Direction{p.Direction_RIGHT, p.Direction_LEFT} {
		x := 2 + 2*id
		q := &player{ID: int32(id + 1), Role: p.NodeRole(id + 1), Dir: d, Body: []cell{{x, 4}, {x - steps[d].X, 4}}}
		b.Players[q.ID] = q
	}
	b.FoodCells[cell{3, 4}] = true
	b.tick()
	for _, q := range b.Players {
		if q.Score != 2 || q.Status != p.PlayerStatus_VIEWING || q.Role != p.NodeRole(q.ID) {
			t.Fatal(q)
		}
	}
}
func TestDirectionAtSeam(t *testing.T) {
	b := empty(config{10, 10, 0, 100})
	q := &player{Body: []cell{{0, 1}, {9, 1}}, Dir: p.Direction_RIGHT}
	b.steer(q, p.Direction_UP, 1)
	b.steer(q, p.Direction_LEFT, 3)
	b.steer(q, p.Direction_DOWN, 0)
	if q.turn != p.Direction_UP {
		t.Fatal(q.turn)
	}
}
func testNode(t *testing.T) *node {
	t.Helper()
	s, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	n := &node{socket: s, games: map[gameKey]listing{}}
	n.reset("")
	return n
}
func TestUDPSession(t *testing.T) {
	for _, mode := range []string{"handover", "timeout"} {
		t.Run(mode, func(t *testing.T) { exerciseSession(t, mode) })
	}
}
func exerciseSession(t *testing.T, mode string) {
	a, b, c := testNode(t), testNode(t), testNode(t)
	nodes := []*node{a, b, c}
	pump := func(until func() bool) {
		t.Helper()
		limit := time.Now().Add(2 * time.Second)
		for time.Now().Before(limit) {
			for _, n := range nodes {
				n.socket.SetReadDeadline(time.Now().Add(2 * time.Millisecond))
				var data [1201]byte
				k, from, e := n.socket.ReadFromUDPAddrPort(data[:])
				if e != nil {
					continue
				}
				m := new(p.GameMessage)
				if e := proto.Unmarshal(data[:k], m); e != nil {
					t.Fatal(e)
				}
				n.receive(packet{a: from, m: m})
			}
			if until() {
				return
			}
		}
		t.Fatal("UDP exchange timed out")
	}
	action := func(n *node, v command) {
		t.Helper()
		if e := n.action(v); e != nil {
			t.Fatal(e)
		}
	}
	action(a, command{Action: "create", Name: "A", Game: "Test", Config: config{20, 20, 1, 1000}})
	for i, client := range nodes[1:] {
		ep := client.socket.LocalAddr().(*net.UDPAddr).AddrPort()
		a.announce(netip.AddrPortFrom(ep.Addr().Unmap(), ep.Port()))
		pump(func() bool { return len(client.games) > 0 })
		action(client, command{Action: "join", Name: "Guest", Game: "Test", Endpoint: a.socket.LocalAddr().String(), Status: p.PlayerStatus_VIEWING})
		pump(func() bool { return client.b != nil && len(a.b.Players) == i+2 })
	}
	action(c, command{Action: "status", Status: 0})
	pump(func() bool { return len(c.b.Players[c.id].Body) == 2 })
	if mode == "handover" {
		action(a, command{Action: "leave"})
	} else {
		// Both followers notice the old master disappearing before its successor sends a snapshot.
		a.reset("")
		now := time.Now()
		for _, client := range []*node{c, b} {
			client.heard[client.host] = now.Add(-time.Second)
			client.timers(now)
		}
	}
	pump(func() bool { return b.leader() && a.name == "" && c.master == b.id && len(c.b.Players) == 2 })
	if b.b.Next != 4 || b.b.Players[b.id].Status != p.PlayerStatus_VIEWING {
		t.Fatal("lost inherited state")
	}
	action(c, command{Action: "leave"})
	pump(func() bool { return c.name == "" && len(b.b.Players) == 1 })
}
func TestJoinLeaveReplay(t *testing.T) {
	n := testNode(t)
	n.action(command{Action: "create", Name: "A", Game: "G", Config: config{10, 10, 0, 100}})
	peer := netip.MustParseAddrPort("127.0.0.1:12345")
	m := &p.GameMessage{GameName: ptr("G"), MsgSeq: ptr(int64(10)), Type: &p.GameMessage_Join{Join: &p.GameMessage_JoinMsg{GameName: ptr("G"), PlayerName: ptr("B"), RequestedStatus: p.PlayerStatus_VIEWING.Enum()}}}
	send := func() { n.receive(packet{a: peer, m: m}) }
	send()
	send()
	if n.b.Next != 3 {
		t.Fatal("duplicate join")
	}
	m = &p.GameMessage{GameName: ptr("G"), SenderId: ptr(int32(2)), ReceiverId: ptr(int32(1)), MsgSeq: ptr(int64(11)), Type: &p.GameMessage_Leave{Leave: &p.GameMessage_LeaveMsg{}}}
	send()
	send()
	if len(n.b.Players) != 1 || n.windows[peer].replies[11].m.GetAck() == nil {
		t.Fatal("missing leave replay")
	}
}
func TestStateWireBound(t *testing.T) {
	b := empty(config{100, 100, 10, 3000})
	b.Next = math.MaxInt32
	b.Order = math.MaxInt32
	for i := 0; i < 6; i++ {
		id := int32(math.MaxInt32 - 1 - i)
		q := &player{ID: id, Name: strings.Repeat("x", 24), Role: p.NodeRole_NORMAL, Type: p.PlayerType_ROBOT, Score: math.MaxInt32, Status: p.PlayerStatus_VIEWING, Addr: netip.AddrPortFrom(netip.MustParseAddr("255.255.255.254"), uint16(65000+i))}
		b.Players[id] = q
		if i == 0 {
			q.Role = p.NodeRole_MASTER
		}
		if i == 1 {
			q.Role = p.NodeRole_DEPUTY
		}
		if i < 4 {
			q.Status = 0
			q.Dir = p.Direction_LEFT
			c := cell{60, 50 + i*3}
			for j := 0; j < 32; j++ {
				q.Body = append(q.Body, c)
				if j%2 == 0 {
					c.X++
				} else {
					c.Y++
				}
			}
		}
	}
	for i := 0; i < 14; i++ {
		b.FoodCells[cell{80 + i, 95}] = true
	}
	id := int32(math.MaxInt32 - 1)
	m := &p.GameMessage{ProtocolVersion: ptr(uint32(2)), MsgSeq: ptr(int64(math.MaxInt64)), SenderId: &id, ReceiverId: ptr(id - 1), GameName: ptr(strings.Repeat("G", 32)), Type: &p.GameMessage_State{State: &p.GameMessage_StateMsg{State: b.snapshot(id)}}}
	data, e := proto.Marshal(m)
	if e != nil || len(data) > 1145 {
		t.Fatalf("size=%d err=%v", len(data), e)
	}
	if _, e := restore(b.config, m.GetState().State, netip.MustParseAddrPort("127.0.0.1:4444"), id); e != nil {
		t.Fatal(e)
	}
}
