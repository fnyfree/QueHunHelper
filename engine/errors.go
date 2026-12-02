package engine

import "errors"

var errNotReady = errors.New("引擎未注册决策函数")
