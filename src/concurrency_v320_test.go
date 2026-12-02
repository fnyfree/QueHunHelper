package main

// concurrency_v320_test.go —— 并发修复回归测试（wholeGameCache 并发读写与越界防护）

import (
	"sync"
	"testing"
)

func TestGameAnalysisCacheConcurrentStress(t *testing.T) {
	c := newGameAnalysisCache("stress-test", 0)
	const goroutines = 8
	const iters = 3000
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				rc, existed := c.getOrCreateRoundCache(i%12, (g+i)%100)
				if rc == nil && !existed {
					t.Errorf("访问器返回异常：rc=nil 且 existed=false")
					return
				}
				if rc := c.getRoundCache((i+1)%12, g%100); rc == nil {
					_ = rc
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestGameAnalysisCacheOOBNoPanic(t *testing.T) {
	c := newGameAnalysisCache("oob-test", 0)
	if rc := c.getRoundCache(99, 0); rc != nil {
		t.Fatalf("越界读取应返回 nil，实际 %+v", rc)
	}
	if rc, existed := c.getOrCreateRoundCache(99, 0); rc != nil || !existed {
		t.Fatalf("越界建槽应返回 (nil,true) 跳过计算，实际 (%v,%v)", rc, existed)
	}
	if rc := c.getRoundCache(0, 999); rc != nil {
		t.Fatalf("ben 越界读取应返回 nil，实际 %+v", rc)
	}
}
