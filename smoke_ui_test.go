//go:build smoke

package main

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
)

// TestSmokeUI drives the real window: it selects a fixture folder, starts a
// compression run, waits for the result and inspects the produced ZIP.
func TestSmokeUI(t *testing.T) {
	fixture := os.Getenv("SMOKE_FIXTURE")
	if fixture == "" {
		t.Fatal("SMOKE_FIXTURE is not set")
	}

	a := app.NewWithID("io.github.khoandev.themecompressor.smoke")
	win := a.NewWindow(windowTitle)
	u := newCompressorUI(win)
	win.SetContent(u.content)
	win.Resize(fyne.NewSize(760, 620))
	win.CenterOnScreen()

	var (
		runErr  error
		summary string
		status  string
		zipPath string
	)

	go func() {
		time.Sleep(1500 * time.Millisecond)
		fyne.Do(func() {
			u.selectFolder(fixture)
			u.onStart()
		})

		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			var done bool
			fyne.DoAndWait(func() { done = !u.running && u.tempZip != "" })
			if done {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}

		fyne.DoAndWait(func() {
			summary = u.summaryLabel.Text
			status = u.statusLabel.Text
			zipPath = u.tempZip
			if zipPath == "" {
				runErr = fmt.Errorf("compression never finished: status %q", status)
			} else if u.saveButton.Disabled() {
				runErr = fmt.Errorf("save button stayed disabled")
			}
		})
		fmt.Printf("\nSMOKE status=%q\nSMOKE summary=%q\nSMOKE zip=%q\n", status, summary, zipPath)

		time.Sleep(6 * time.Second)
		fyne.DoAndWait(func() { win.Close() })
	}()

	win.ShowAndRun()
	if runErr != nil {
		t.Fatal(runErr)
	}
	if !strings.Contains(summary, "ảnh đã nén") {
		t.Fatalf("summary = %q", summary)
	}

	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip %s: %v", zipPath, err)
	}
	defer r.Close()
	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
	}
	root := filepath.Base(fixture)
	for _, want := range []string{
		root + "/",
		root + "/photo.jpg",
		root + "/logo.png",
		root + "/scan.tiff",
		root + "/anim.gif",
		root + "/icon.bmp",
		root + "/art.webp",
		root + "/notes.txt",
		root + "/sub/inner.txt",
		root + "/empty/",
	} {
		if !names[want] {
			t.Errorf("zip missing %q", want)
		}
	}
	os.Remove(zipPath)
}
