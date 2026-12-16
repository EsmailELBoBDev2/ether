package atomicfile

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"golang.org/x/sys/windows"
)

func TestReadRetriesSharingViolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ready.json")
		const marker = `{"ready":true}`
		if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		lock := os.NewFile(uintptr(handle), path)
		defer lock.Close()

		type result struct {
			data []byte
			err  error
		}
		done := make(chan result, 1)
		go func() {
			data, err := Read(context.Background(), path)
			done <- result{data: data, err: err}
		}()

		synctest.Wait()
		select {
		case got := <-done:
			t.Fatalf("read returned while the exclusive handle was open: %q, %v", got.data, got.err)
		default:
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		got := <-done
		if got.err != nil || string(got.data) != marker {
			t.Fatalf("read after releasing the exclusive handle = %q, %v", got.data, got.err)
		}
	})
}
