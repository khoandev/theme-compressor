package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/widget"

	"github.com/khoandev/theme-compressor/internal/compressor"
)

const (
	appID       = "io.github.khoandev.themecompressor"
	windowTitle = "Theme Compressor"

	levelPreference = "compressionLevel"
)

// levelChoice pairs a compressor level with the text shown in the select box.
type levelChoice struct {
	level compressor.Level
	label string
	hint  string
}

var levelChoices = []levelChoice{
	{compressor.LevelHighQuality, "Chất lượng cao", "Giữ nhiều chi tiết nhất, tệp lớn hơn."},
	{compressor.LevelBalanced, "Cân bằng (khuyên dùng)", "Cân bằng giữa chất lượng và dung lượng."},
	{compressor.LevelStrong, "Nén mạnh", "Tệp nhỏ nhất, chấp nhận mất chi tiết."},
	{compressor.LevelLossless, "Lossless", "Không mất dữ liệu: JPEG giữ nguyên, PNG chỉ nén không mất mát."},
}

func levelByKey(key string) levelChoice {
	choice := levelChoices[1]
	for _, c := range levelChoices {
		if string(c.level) == key {
			choice = c
		}
	}
	return choice
}

type compressorUI struct {
	win     fyne.Window
	prefs   fyne.Preferences
	content fyne.CanvasObject

	folder  string
	tempZip string
	running bool
	saving  bool
	level   compressor.Level

	folderLabel  *widget.Label
	levelSelect  *widget.Select
	levelHint    *widget.Label
	browseButton *widget.Button
	startButton  *widget.Button
	saveButton   *widget.Button
	progress     *widget.ProgressBar
	statusLabel  *widget.Label
	summaryLabel *widget.Label
}

func run(a fyne.App) {
	win := a.NewWindow(windowTitle)
	u := newCompressorUI(win, a.Preferences())
	win.SetContent(u.content)
	win.Resize(fyne.NewSize(760, 620))
	win.CenterOnScreen()
	win.SetOnDropped(u.onDropped)
	// Wrapped labels cache a height measured before the window had its final
	// width; refresh once so the first paint uses the real heights.
	u.content.Refresh()
	win.ShowAndRun()
}

func newCompressorUI(win fyne.Window, prefs fyne.Preferences) *compressorUI {
	u := &compressorUI{win: win, prefs: prefs}

	title := widget.NewLabelWithStyle("Nén ảnh trong thư mục", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	help := widget.NewLabel("Kéo thả thư mục vào cửa sổ hoặc bấm “Chọn thư mục”.")
	help.Wrapping = fyne.TextWrapWord

	u.folderLabel = widget.NewLabel("Chưa chọn thư mục")
	u.folderLabel.Truncation = fyne.TextTruncateEllipsis

	u.browseButton = widget.NewButton("Chọn thư mục", u.onBrowse)
	folderRow := container.NewBorder(nil, nil, nil, u.browseButton, u.folderLabel)

	choice := levelByKey(prefs.StringWithFallback(levelPreference, string(compressor.LevelBalanced)))
	u.level = choice.level

	labels := make([]string, 0, len(levelChoices))
	for _, c := range levelChoices {
		labels = append(labels, c.label)
	}
	u.levelSelect = widget.NewSelect(labels, nil)
	// Selecting before wiring OnChanged keeps the stored value from being
	// rewritten on start-up.
	u.levelSelect.SetSelected(choice.label)

	u.levelHint = widget.NewLabel(choice.hint)
	u.levelHint.Wrapping = fyne.TextWrapWord
	u.levelSelect.OnChanged = u.onLevelChanged

	levelRow := container.NewBorder(nil, nil, nil, nil, u.levelSelect)
	levelBox := container.NewVBox(
		widget.NewLabelWithStyle("Mức độ nén", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		levelRow,
		u.levelHint,
	)

	note := widget.NewLabel("JPEG, PNG, WebP, GIF, TIFF và BMP được nén lại bằng bộ mã hoá tốt nhất; định dạng khác và tệp không phải ảnh giữ nguyên. Ảnh nào nén xong không nhỏ hơn sẽ giữ bản gốc.")
	note.Wrapping = fyne.TextWrapWord

	u.startButton = widget.NewButton("Bắt đầu nén", u.onStart)
	u.saveButton = widget.NewButton("Lưu file ZIP", u.onSave)
	u.progress = widget.NewProgressBar()

	u.statusLabel = widget.NewLabel("Chọn một thư mục để bắt đầu.")
	u.statusLabel.Truncation = fyne.TextTruncateEllipsis

	u.summaryLabel = widget.NewLabel("")
	u.summaryLabel.Wrapping = fyne.TextWrapWord

	// The controls fill the window from the top; the spacer pushes the save
	// button to the bottom, and the whole block scrolls if the window gets short.
	u.content = container.NewVScroll(container.NewPadded(container.NewVBox(
		title,
		help,
		folderRow,
		widget.NewSeparator(),
		levelBox,
		note,
		widget.NewSeparator(),
		u.startButton,
		u.progress,
		u.statusLabel,
		u.summaryLabel,
		layout.NewSpacer(),
		u.saveButton,
	)))
	u.refreshControls()
	return u
}

// onLevelChanged stores the chosen level and updates its explanation.
func (u *compressorUI) onLevelChanged(label string) {
	for _, c := range levelChoices {
		if c.label == label {
			u.level = c.level
			u.levelHint.SetText(c.hint)
			u.prefs.SetString(levelPreference, string(c.level))
			return
		}
	}
}

// refreshControls derives every control state from the current machine state.
func (u *compressorUI) refreshControls() {
	busy := u.running || u.saving

	if busy {
		u.browseButton.Disable()
		u.levelSelect.Disable()
	} else {
		u.browseButton.Enable()
		u.levelSelect.Enable()
	}

	if !busy && u.folder != "" {
		u.startButton.Enable()
	} else {
		u.startButton.Disable()
	}

	if !busy && u.tempZip != "" {
		u.saveButton.Enable()
	} else {
		u.saveButton.Disable()
	}
}

func (u *compressorUI) onBrowse() {
	if u.running || u.saving {
		return
	}
	d := dialog.NewFolderOpen(func(lu fyne.ListableURI, err error) {
		if err != nil || lu == nil {
			return
		}
		folder, pickErr := pickFolder([]string{lu.Path()})
		if pickErr != nil {
			dialog.ShowError(pickErr, u.win)
			return
		}
		u.selectFolder(folder)
	}, u.win)
	d.Show()
}

func (u *compressorUI) onDropped(_ fyne.Position, uris []fyne.URI) {
	if u.running || u.saving {
		return
	}
	paths := make([]string, 0, len(uris))
	for _, uri := range uris {
		if uri.Scheme() != "file" {
			continue
		}
		paths = append(paths, uri.Path())
	}
	folder, err := pickFolder(paths)
	if err != nil {
		u.statusLabel.SetText("Vui lòng chọn một thư mục.")
		dialog.ShowError(err, u.win)
		return
	}
	u.selectFolder(folder)
}

// selectFolder installs a new source folder and clears any previous result.
func (u *compressorUI) selectFolder(folder string) {
	if u.tempZip != "" {
		os.Remove(u.tempZip)
		u.tempZip = ""
	}
	u.folder = folder
	u.folderLabel.SetText(folder)
	u.statusLabel.SetText("Sẵn sàng nén thư mục đã chọn.")
	u.summaryLabel.SetText("")
	u.progress.SetValue(0)
	u.content.Refresh()
	u.refreshControls()
}

func (u *compressorUI) onStart() {
	if u.running || u.saving || u.folder == "" {
		return
	}
	tmp, err := os.CreateTemp("", "theme-compressor-*.zip")
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	tempPath := tmp.Name()
	tmp.Close()

	folder := u.folder
	level := u.level
	u.tempZip = ""
	u.running = true
	u.refreshControls()
	u.statusLabel.SetText("Đang quét thư mục…")
	u.summaryLabel.SetText("")
	u.progress.SetValue(0)

	go func() {
		res, runErr := compressor.CompressFolder(folder, tempPath, level, func(done, total int, current string) {
			fyne.Do(func() {
				if total > 0 {
					u.progress.SetValue(float64(done) / float64(total))
				}
				if u.running {
					u.statusLabel.SetText(fmt.Sprintf("Đang nén… %d/%d — %s", done, total, current))
				}
			})
		})

		fyne.Do(func() {
			u.running = false
			if runErr != nil {
				os.Remove(tempPath)
				u.statusLabel.SetText("Lỗi: " + runErr.Error())
				u.refreshControls()
				dialog.ShowError(runErr, u.win)
				return
			}
			u.tempZip = tempPath
			u.progress.SetValue(1)
			u.statusLabel.SetText("Hoàn tất.")
			u.summaryLabel.SetText(summaryText(res))
			// The summary gains a line on success, so re-run the layout to give
			// the wrapped label the height it now needs.
			u.content.Refresh()
			u.refreshControls()
		})
	}()
}

func (u *compressorUI) onSave() {
	if u.running || u.saving || u.tempZip == "" {
		return
	}
	source := u.tempZip
	d := dialog.NewFileSave(func(w fyne.URIWriteCloser, err error) {
		if err != nil || w == nil {
			return
		}
		dest := w.URI().Path()
		u.saving = true
		u.refreshControls()
		u.statusLabel.SetText("Đang lưu ZIP…")

		go func() {
			copyErr := copyFile(source, w)
			fyne.Do(func() {
				u.saving = false
				if copyErr != nil {
					os.Remove(dest)
					u.statusLabel.SetText("Không thể lưu ZIP: " + copyErr.Error())
					u.refreshControls()
					dialog.ShowError(fmt.Errorf("Không thể lưu ZIP: %w", copyErr), u.win)
					return
				}
				u.statusLabel.SetText("Đã lưu ZIP.")
				u.refreshControls()
				dialog.ShowInformation("Đã lưu ZIP", "Đã lưu tại:\n"+dest, u.win)
			})
		}()
	}, u.win)
	d.SetFileName(filepath.Base(u.folder) + "-compressed.zip")
	d.SetFilter(storage.NewExtensionFileFilter([]string{".zip"}))
	d.Show()
}

// copyFile streams src into dst and closes dst, so the caller only reacts to
// the returned error.
func copyFile(src string, dst io.WriteCloser) error {
	in, err := os.Open(src)
	if err != nil {
		dst.Close()
		return err
	}
	defer in.Close()

	if _, err := io.Copy(dst, in); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}

// pickFolder returns the absolute path of the first directory in paths.
func pickFolder(paths []string) (string, error) {
	for _, p := range paths {
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			continue
		}
		abs, absErr := filepath.Abs(p)
		if absErr != nil {
			continue
		}
		return abs, nil
	}
	return "", errors.New("Vui lòng chọn một thư mục.")
}

func summaryText(res compressor.Result) string {
	line := fmt.Sprintf("%d ảnh đã nén · %d ảnh giữ nguyên · %d tệp khác · ZIP %s",
		res.ImagesCompressed, res.ImagesKept, res.FilesCopied, humanBytes(res.ArchiveSize))

	if res.ImagesCompressed+res.ImagesKept+res.ImagesInvalid > 0 {
		saved := res.ImageBytesBefore - res.ImageBytesAfter
		pct := 0.0
		if res.ImageBytesBefore > 0 {
			pct = float64(saved) / float64(res.ImageBytesBefore) * 100
		}
		line += fmt.Sprintf("\nẢnh: %s → %s (tiết kiệm %s, %.1f%%)",
			humanBytes(res.ImageBytesBefore), humanBytes(res.ImageBytesAfter), humanBytes(saved), pct)
	}
	if res.ImagesInvalid > 0 {
		line += fmt.Sprintf(" · %d ảnh lỗi giữ nguyên", res.ImagesInvalid)
	}
	return line
}

// humanBytes renders a byte count with a 1024-based unit and one decimal.
func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	value := float64(n) / 1024
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
