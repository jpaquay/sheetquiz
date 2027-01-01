package sheets

import (
	"testing"
)

func TestSheetsHardenR54TruncateForErr(t *testing.T) {
	if got := truncateForErr("hello", 0); got != "hello" {
		t.Errorf("expected 'hello', got %q", got)
	}
	if got := truncateForErr("hello", 10); got != "hello" {
		t.Errorf("expected 'hello', got %q", got)
	}
	if got := truncateForErr("hello world", 5); got != "hello…" {
		t.Errorf("expected 'hello…', got %q", got)
	}
	if got := truncateForErr("こんにちは世界", 3); got != "こんに…" {
		t.Errorf("expected 'こんに…', got %q", got)
	}
}
