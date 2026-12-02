package main

import (
	"testing"
	"github.com/stretchr/testify/assert"
)

func Test_checkNewVersion(t *testing.T) {
	latestVersionTag, err := fetchLatestVersionTag()
	if err != nil {
		t.Skip("GitHub 访问失败（离线/限流环境），跳过:", err) // v3.32：网络耦合不作为回归信号
	}
	assert.NotEmpty(t, latestVersionTag)
}
