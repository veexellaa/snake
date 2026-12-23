package protocol_test

import (
	"fmt"
	"google.golang.org/protobuf/proto"
	p "snake/protocol"
)

// A discovery datagram contains one protobuf envelope with no length prefix.
func ExampleGameMessage() {
	request := &p.GameMessage{ProtocolVersion: proto.Uint32(2), MsgSeq: proto.Int64(17), Type: &p.GameMessage_Discover{Discover: &p.GameMessage_DiscoverMsg{}}}
	packet, err := proto.Marshal(request)
	if err != nil {
		panic(err)
	}
	var decoded p.GameMessage
	if err := proto.Unmarshal(packet, &decoded); err != nil {
		panic(err)
	}
	fmt.Println(decoded.GetProtocolVersion(), decoded.GetMsgSeq(), decoded.GetDiscover() != nil)
	// Output: 2 17 true
}
