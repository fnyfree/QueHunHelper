package api

import (
	"github.com/golang/protobuf/proto"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
)

// Wrapper 的消息类型（原定义于已删除的 liqi.go WebSocketClient，帧编解码仍在使用）
const (
	MessageTypeNotify   = 1
	MessageTypeRequest  = 2
	MessageTypeResponse = 3
)

func WrapMessage(name string, message proto.Message) (data []byte, err error) {
	data, err = proto.Marshal(message)
	if err != nil {
		return
	}
	wrap := lq.Wrapper{
		Name: name,
		Data: data,
	}
	return proto.Marshal(&wrap)
}

func UnwrapData(rawData []byte) (methodName string, data []byte, err error) {
	wrapper := lq.Wrapper{}
	if err = proto.Unmarshal(rawData, &wrapper); err != nil {
		return
	}
	return wrapper.GetName(), wrapper.GetData(), nil
}

// TODO: auto UnwrapMessage by methodName

func UnwrapMessage(rawData []byte, message proto.Message) error {
	methodName, data, err := UnwrapData(rawData)
	if err != nil {
		return err
	}
	// TODO: assert methodName when its not empty
	_ = methodName
	return proto.Unmarshal(data, message)
}
