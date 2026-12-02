package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnchorWorkingDirFromAnotherCopy(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	// 场景 1：完整源码目录（含 localLiqiPath）
	srcApp, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{srcApp, other} {
		marker := filepath.Join(dir, localLiqiPath)
		if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chdir(other); err != nil {
		t.Fatal(err)
	}
	if err := anchorWorkingDirToExe(filepath.Join(srcApp, "quehun.exe")); err != nil {
		t.Fatal(err)
	}
	got, err := os.Getwd()
	if err != nil || !strings.EqualFold(got, srcApp) {
		t.Fatalf("源码目录启动目录 %q，期望 %q (%v)", got, srcApp, err)
	}

	// 场景 2：便携发布目录（无 localLiqiPath，仅含 config.json + engine-bin）
	relApp := t.TempDir()
	if err := os.WriteFile(filepath.Join(relApp, "config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(relApp, "engine-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(other); err != nil {
		t.Fatal(err)
	}
	if err := anchorWorkingDirToExe(filepath.Join(relApp, "quehun.exe")); err != nil {
		t.Fatal(err)
	}
	got2, err := os.Getwd()
	if err != nil || !strings.EqualFold(got2, relApp) {
		t.Fatalf("发布目录启动目录 %q，期望 %q (%v)", got2, relApp, err)
	}
}

func TestAnchorWorkingDirPreservesGoRunTempExe(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(projectDir); err != nil {
		t.Fatal(err)
	}

	fakeGoRunExe := filepath.Join(os.TempDir(), "go-build99999", "b001", "exe", "src.exe")
	if err := anchorWorkingDirToExe(fakeGoRunExe); err != nil {
		t.Fatal(err)
	}
	got, err := os.Getwd()
	if err != nil || !strings.EqualFold(got, projectDir) {
		t.Fatalf("go run 临时目录不应切走工作目录: got=%q want=%q (%v)", got, projectDir, err)
	}
}

func TestDefaultConfigPausedManually(t *testing.T) {
	if !defaultGameConfig().BotPausedManually {
		t.Fatal("defaultGameConfig().BotPausedManually 必须为 true（首次启动默认纯提示模式）")
	}
}
