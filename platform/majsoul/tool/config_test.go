package tool

import "testing"

func TestGetMajsoulWebSocketURL(t *testing.T) {
	u, err := GetMajsoulWebSocketURL()
	if err != nil {
		t.Skipf("无法连接雀魂服务器（网络受限环境），跳过: %v", err)
	}
	t.Log(u)
}
