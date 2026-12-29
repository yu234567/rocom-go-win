package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTrimLogFileLimit 验证磁盘日志超限后按行裁掉最旧的 1/4、保留 BOM 与最新行。
func TestTrimLogFileLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rocom-test.log")
	var b bytes.Buffer
	b.Write([]byte{0xEF, 0xBB, 0xBF})
	for i := 0; i < 40; i++ {
		b.WriteString("OLD-")
		b.WriteString(strings.Repeat("x", 60))
		b.WriteByte('\n')
	}
	b.WriteString("NEW-KEY-LINE\n")
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	trimLogFileLimit(p, 1000)
	out, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out, []byte{0xEF, 0xBB, 0xBF}) {
		t.Error("BOM 丢失")
	}
	if !bytes.Contains(out, []byte("NEW-KEY-LINE")) {
		t.Error("最新行被误删")
	}
	if strings.Count(string(out), "OLD-") >= 40 {
		t.Errorf("最旧行没被裁掉: 仍有 %d 条", strings.Count(string(out), "OLD-"))
	}
	if strings.Count(string(out), "OLD-") > 30 {
		t.Errorf("裁剪量不足: 仍有 %d 条", strings.Count(string(out), "OLD-"))
	}
	if len(out) >= b.Len() {
		t.Errorf("裁剪后未变小: %d -> %d", b.Len(), len(out))
	}
}
