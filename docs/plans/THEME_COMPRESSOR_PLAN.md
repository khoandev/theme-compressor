# Theme Compressor — Fyne folder image compressor

## Context

Build a new Fyne desktop app in this empty workspace. The user drags a folder (or picks it) containing an arbitrary tree; the app compresses the images it supports, keeps every other file byte-identical, shows progress, and lets the user save a ZIP that preserves the full directory tree.

User decisions already made: Vietnamese UI, private GitHub repo `khoandev/theme-compressor`, and **fully self-contained end-user artifacts** — no Go/Fyne/image library installation. All libraries are compiled into the binary; Windows ships any required MinGW runtime DLLs beside the `.exe`; macOS ships a `.app` bundle. Build-machine installs (Go, Fyne CLI, gcc) are allowed in CI only.

Scope: JPEG (`.jpg`, `.jpeg`, `.jfif`) and PNG (`.png`) are recompressed. GIF, WebP, HEIC, BMP, TIFF, and non-image files are copied unchanged. Formats are preserved; source files are never modified. The ZIP contains the source folder as its root, so extraction recreates the tree instead of scattering files.

Local environment: macOS 12 x86_64, Go 1.27.5, clang, `gh` authenticated as `khoandev` with `repo` + `workflow` scopes. Workspace has no git repo. Repo name is currently free.

## Approach

### 1. Create the compressor core

Create module `github.com/khoandev/theme-compressor` with `go 1.24.0`; only direct dependency `fyne.io/fyne/v2 v2.8.4`. Run `go mod tidy` (downloads Fyne and its indirect modules; no external image codec).

New files:
- `internal/compressor/compressor.go`
- `internal/compressor/exif.go`
- tests listed under Verification

Public API:

```go
type Result struct {
    ImagesCompressed int
    ImagesKept       int   // valid image kept because re-encoding was not smaller
    ImagesInvalid    int   // decode/encode failed; original copied
    FilesCopied      int   // regular non-image files
    Symlinks         int
    SpecialSkipped   int   // sockets, FIFOs, devices
    ImageBytesBefore int64
    ImageBytesAfter  int64
    ArchiveSize      int64
}

// progress is called once with (0,total,"") after scanning, then after every
// processed archive entry with done 1..total and current = path relative to
// srcDir ("." for the root). It may be nil. Called from the worker goroutine.
func CompressFolder(srcDir, destZip string, jpegQuality int, progress func(done, total int, current string)) (Result, error)
```

Validation and safety:
- Reject `jpegQuality < 1 || > 100`.
- `filepath.Clean`/`Abs` the source; require an existing directory.
- Reject a filesystem root (zip root name would be `/` or `C:\`).
- Scan with `filepath.WalkDir` before creating the ZIP. Any walk/stat error aborts. Hidden files are included.
- Create the destination only after a successful scan. On any fatal error, close and remove the partial ZIP.
- Source tree is read-only throughout.

ZIP layout and entry behavior:
- Root entry/name prefix is `filepath.Base(cleanSource) + "/"`.
- Include an explicit entry for every directory, including empty ones, so the full tree survives.
- ZIP names use forward slashes; never embed absolute paths.
- Directory, symlink, and image entries use `zip.Store`; non-image regular files use `zip.Deflate` (extracted bytes still identical).
- Preserve mode and mtime via `zip.FileInfoHeader`.
- Symlinks are stored as symlink entries (mode preserved, target as content); never followed.
- Special files are skipped and counted; never opened.
- Non-image files are streamed into the ZIP and counted; bytes are unchanged after extraction.

Image behavior:
- JPEG: decode with `image/jpeg`; read EXIF orientation from the original JPEG APP1/TIFF data and, when orientation is 2–8, transform the decoded pixels so the result displays correctly. Encode with `jpeg.Encode` at the selected quality. EXIF is not copied; metadata is dropped on re-encode.
- PNG: decode with `image/png`, encode with `png.Encoder{CompressionLevel: png.BestCompression}`. Lossless.
- Replace image bytes only when the encoded result is strictly smaller than the original. Otherwise keep original bytes and count `ImagesKept` (or `ImagesInvalid` on decode/encode failure). This also keeps original EXIF when compression would enlarge the file.
- Count original/selected image bytes into `ImageBytesBefore`/`ImageBytesAfter`.

EXIF orientation details in `exif.go`:
- Bounds-checked JPEG marker walk; stop at SOS; parse APP1 `Exif\0\0`.
- TIFF header: `II`/`MM`, magic 42, IFD0 offset; find tag `0x0112` (type SHORT, count 1).
- Return orientation 1 on any malformed/missing data (never panic).
- `orient(image.Image, int) image.Image` handles 1–8, including dimension swap for 5–8; use an `image.NewRGBA` target with a correct coordinate mapping.
- Tests cover malformed data and orientation 6 pixel placement.

Fatal errors (walk, open, ZIP write/close) return wrapped errors with path context. Per-image decode errors are non-fatal fallbacks. After successful close, `ArchiveSize` is the final file size.

### 2. Build the Vietnamese Fyne UI

New files: `main.go`, `ui.go`, `ui_test.go`.

Startup:
- `app.NewWithID("io.github.khoandev.themecompressor")` (also namespaces preferences).
- Window title `Theme Compressor`; initial size 760×620; centered; resizable.
- No `FyneApp.toml` (CI passes packaging flags explicitly, avoiding build-counter edits).

Presets (identifiers English, UI text Vietnamese):

| key | label | JPEG quality |
|---|---|---|---|
| `light` | `Nhẹ — JPEG chất lượng 90` | 90 |
| `balanced` | `Cân bằng — khuyến nghị (JPEG 80)` | 80 |
| `strong` | `Mạnh — JPEG chất lượng 60` | 60 |

- Persist the selected key with `Preferences().SetString("compressionPreset", key)`; load with `StringWithFallback(..., "balanced")`, falling back to balanced for unknown values.
- `widget.NewSelect` with the labels; OnChanged maps label→preset.

Layout, top to bottom, inside `container.NewPadded`:
1. Bold label `Nén ảnh trong thư mục`.
2. Wrapped help label `Kéo thả thư mục vào cửa sổ hoặc bấm “Chọn thư mục”.`
3. `container.NewBorder(nil,nil,nil,browseButton,folderLabel)`; folder label starts `Chưa chọn thư mục`, uses `Truncation = fyne.TextTruncateEllipsis`; browse button `Chọn thư mục`.
4. Separator.
5. Label `Mức nén`, preset select, wrapped format note: `JPEG được mã hóa lại (không giữ EXIF). PNG được nén không mất dữ liệu. Các định dạng khác giữ nguyên.`
6. Separator.
7. Start button `Bắt đầu nén` (disabled until a folder is selected).
8. Full-width progress bar; status label (`Truncation = fyne.TextTruncateEllipsis`); wrapped summary label; save button `Lưu file ZIP` (disabled until a ZIP exists).
- Initial status: `Chọn một thư mục để bắt đầu.`

Selection:
- `win.SetOnDropped(func(fyne.Position, []fyne.URI))`; ignore while busy. Accept only `file` scheme; map `URI.Path()` values to `pickFolder`.
- `pickFolder(paths []string) (string, error)` stats paths in order, ignores non-directories/errors, returns the absolute path of the first directory; if none, error. A dropped file therefore shows `Vui lòng chọn một thư mục.` and does not replace the current selection.
- Browse uses `dialog.NewFolderOpen`, then the same `pickFolder` with the returned path.
- On new selection: remove any previous temp ZIP, clear result/summary, reset progress/status, disable save, enable start, update label. Dropping multiple items uses the first directory.

State machine: `busy = running || saving`; `refreshControls()` always:
- browse + preset enabled iff not busy;
- start enabled iff not busy and a folder is selected;
- save enabled iff not busy and `tempZip != ""`.
Every state transition calls it. Status/summary/progress are otherwise independent.

Compression run:
- Create an empty temp file via `os.CreateTemp("", "theme-compressor-*.zip")`, close it, pass its path to the compressor (which truncates it).
- Set `running=true`, refresh controls, set status `Đang quét thư mục…`, progress 0.
- Worker goroutine calls `CompressFolder(folder, temp, preset.quality, progressFn)`.
- `progressFn` marshals each update with `fyne.Do`: set progress `done/total` (guard total>0); while running set status `Đang nén… %d/%d — %s`.
- Completion via `fyne.Do`: set running false; on error, clear temp/save state, set `Lỗi: <error>`, show an error dialog titled `Lỗi`; on success, store `tempZip`, set progress 1, status `Hoàn tất.`, fill summary, enable save, refresh controls.
- Summary format on success: `<n> ảnh đã nén · <m> ảnh giữ nguyên · <k> tệp khác · ZIP <size>`; a second line `Ảnh: <before> → <after> (tiết kiệm <bytes>, <pct>%)` when images exist; append ` · <x> ảnh lỗi giữ nguyên` when `ImagesInvalid > 0`. Format sizes with a 1024-based `humanBytes` helper and one decimal.

Saving:
- Save button opens `dialog.NewFileSave`; set filename `<source folder base>-compressed.zip` and filter `storage.NewExtensionFileFilter([]string{".zip"})`.
- Nil writer/err means canceled, leave state unchanged.
- On writer: open the temp ZIP; set `saving=true`, refresh, status `Đang lưu ZIP…`; copy in a goroutine with `io.Copy`, then close writer and source. Compute destination path from the writer URI before closing. On copy/close error, best-effort remove the partial destination. Return to the UI with `fyne.Do`; on success show `dialog.ShowInformation("Đã lưu ZIP", "Đã lưu tại:\n<path>")` and keep the temp ZIP (so it can be saved again); on failure show `Không thể lưu ZIP` with the error and keep the temp ZIP.
- While saving, all other controls are disabled.

Threading: no UI widget access outside the Fyne event goroutine; all background updates use `fyne.Do`. Never call dialogs from the worker.

Test in `ui_test.go`: `pickFolder` accepts a directory, rejects file-only input, and picks the first directory from mixed input (temp dirs; no GUI needed).

### 3. Add the packaging icon

Create `assets/icon.png` as a committed 1024×1024 RGBA PNG. Generate it once with a temporary stdlib Go program (no external tools), then delete the program:
- Transparent outside a rounded square with corner radius 220.
- Vertical gradient fill `#0EA5E9` (top) → `#1D4ED8` (bottom).
- White folder glyph: tab from x=250..500, y=300..370 (rounded top corners); body x=250..774, y=350..740, corner radius 40.
- Blue `#075985` down arrow centered on the folder: shaft x=486..538, y=430..590; head triangle (416,570), (608,570), (512,690).
- Verify `sips -g pixelWidth -g pixelHeight` reports 1024×1024; view the PNG once.

CI uses `-icon assets/icon.png`; macOS uses `-use-raw-icon` so Fyne does not apply its own black-border preprocessing.

### 4. Add self-contained CI builds

Create `.github/workflows/build.yml`:
- Name `Build`; triggers `push` to `main` and `workflow_dispatch`; `permissions: contents: read`.
- Both jobs run `actions/checkout@v4`, `actions/setup-go@v5` with `go-version: '1.24.x'`, install Fyne CLI pinned with `go install fyne.io/tools/cmd/fyne@v1.7.5`, run `go test ./...`, then package.
- **macos-latest**:
  ```bash
  F="$(go env GOPATH)/bin/fyne"
  "$F" package -os darwin -name ThemeCompressor -icon assets/icon.png \
    -app-id io.github.khoandev.themecompressor -app-version 1.0.0 -app-build 1 \
    -release -use-raw-icon
  lipo -info ThemeCompressor.app/Contents/MacOS/theme-compressor
  codesign --force --deep --sign - ThemeCompressor.app
  codesign --verify --deep --strict ThemeCompressor.app
  ditto -c -k --sequesterRsrc --keepParent ThemeCompressor.app theme-compressor-macos-universal.zip
  ```
  Upload artifact `theme-compressor-macos-universal` with path `theme-compressor-macos-universal.zip`; `if-no-files-found: error`.
- **windows-latest**:
  - PowerShell step adds `C:\msys64\mingw64\bin` to `$GITHUB_PATH`; next step verifies `gcc --version` (MSYS2 is preinstalled on the runner, not on PATH).
  - Package:
    ```powershell
    $fyne = Join-Path (go env GOPATH) 'bin\fyne.exe'
    & $fyne package -os windows -name ThemeCompressor -icon assets/icon.png `
      -app-id io.github.khoandev.themecompressor -app-version 1.0.0 -app-build 1 -release
    ```
  - Build a self-contained `dist` folder: copy `ThemeCompressor.exe`; parse imported DLLs with `C:\msys64\mingw64\bin\objdump.exe -p` (`DLL Name:` lines); copy any imported DLL that exists under `C:\msys64\mingw64\bin` into `dist` (system DLLs such as KERNEL32/USER32/OPENGL32 are provided by Windows). Print the import list and `dist` contents as evidence.
  - Upload artifact `theme-compressor-windows-amd64` with path `dist/`.
- Artifacts are the user-facing builds. No FyneApp.toml, Go, Fyne, gcc, or MSYS2 is required on the target machine.
- macOS artifact is ad-hoc signed only. Without an Apple Developer ID/notarization, Gatekeeper may require right-click → Open; no paid credentials exist. Windows exe is unsigned; SmartScreen may warn. Do not add bogus signing.

### 5. Publish the private repo and let CI build

- Add `.gitignore`: `/theme-compressor`, `/ThemeCompressor.exe`, `/ThemeCompressor.app/`, `/dist/`, `/*.zip`, `.DS_Store`.
- Initialize git on `main`, commit all source/assets/workflow with conventional message `feat: add Fyne folder image compressor with CI builds`.
- Create the private repo exactly as approved:
  ```bash
  gh repo create khoandev/theme-compressor --private --source=. --remote=origin --push \
    --description "Fyne desktop app that compresses images in a folder and exports the full tree as a ZIP"
  ```
  If creation reports the repo exists/creation is denied, stop and report; never create a public repo or force-push.
- Find the triggered run (`gh run list --workflow build.yml --limit 1 --json databaseId,...`) and wait with `gh run watch <id> --exit-status` using a long timeout. On failure, read the failing step, fix, use a conventional `fix:` commit, push, and repeat until green.

## Critical files & anchors

- `internal/compressor/compressor.go` — new pipeline, ZIP tree, stats/progress, image fallback rules.
- `internal/compressor/exif.go` — new bounds-checked APP1/TIFF orientation parser and 8-way pixel transform.
- `ui.go` — new Fyne state machine, drop/browse handling, worker + `fyne.Do` progress, save copy.
- `internal/compressor/compressor_test.go` — new deterministic fixtures for ZIP tree, fallbacks, progress, EXIF.
- `.github/workflows/build.yml` — new native macOS/Windows packaging; Windows DLL bundling is the self-contained guarantee.

## Verification

Run after the last edit; report actual results.

1. **Unit/behavior checks** — `go vet ./...`, then `go test ./...`:
   - Tree fixture: nested dirs, empty dir, JPEG, PNG, uppercase extension, `.txt`, corrupt `.jpg`. Assert ZIP opens; root prefix exists; every source entry has the correct name; empty dir entry exists; non-image bytes are identical after extraction; corrupt JPEG is byte-identical and counted `ImagesInvalid=1`; source files are unchanged.
   - Image checks: valid JPEG re-encodes and remains decodable; PNG remains valid/lossless; a large quality-100 JPEG becomes strictly smaller at quality 60 (assert `ImagesCompressed>0`); output-larger path keeps original bytes.
   - Progress: first call is `(0,total,"")`; done is monotonic; final done equals total; total includes root/dirs/files.
   - EXIF: crafted APP1 orientation 6 parses as 6; `orient` on a 2×3 image yields 3×2 with the expected moved corner; malformed/truncated EXIF returns 1 without panic.
   - API edge: quality 0 and 101 return errors.
   - UI selection: `go test ./...` includes `pickFolder` tests for directory, file rejection, mixed input.
2. **Local GUI smoke** — build `go build -o /tmp/theme-compressor .`; generate a fixture folder containing nested dirs, a real JPEG, PNG, empty dir, and text file; launch the app. Verify the window renders all controls; select the fixture; choose each preset and confirm persistence after relaunch; run compression and observe the progress bar/status advancing; save the ZIP; unzip it and compare the tree and non-image hashes with the source; confirm images open.
   - Attempt one real drag-and-drop of a folder into the window. If the GUI cannot be driven programmatically, capture a screenshot of the launched app and report the interaction limit; do not claim the drag gesture was exercised unless it actually was.
3. **CI proof** — after push, require a green run. `gh run download <id> -D /tmp/tc-artifacts`:
   - macOS: extract the inner ZIP with `ditto -x -k`; `lipo -info ThemeCompressor.app/Contents/MacOS/theme-compressor` must list `x86_64` and `arm64`; `otool -L` must show only system libraries/frameworks; `codesign --verify --deep --strict` passes; launch the downloaded x86_64 app locally and confirm the window opens.
   - Windows: `file`/artifact listing must show `ThemeCompressor.exe` as PE32+ x86-64; if the CI import listing showed MinGW DLL imports, the same DLL files must be present in the artifact folder; no MSYS2 install is permitted on the user machine. A Windows GUI cannot be run on this Mac, so report that limitation rather than claiming runtime verification there.
   - Confirm artifact names `theme-compressor-macos-universal` and `theme-compressor-windows-amd64` exist and the workflow run is green.
4. Remove throwaway fixture/icon-generator scripts and temporary directories created for verification; do not commit build outputs.

## Assumptions & contingencies

- Private repo `khoandev/theme-compressor` is the approved destination. No public release and no installer/DMG/MSI are expected; Actions artifacts are the binaries.
- No code-signing identities are available. macOS artifacts are ad-hoc signed; Windows artifacts are unsigned. Gatekeeper/SmartScreen warnings are expected and do not imply missing app libraries.
- Supported compression formats are exactly JPEG/PNG; this keeps the app self-contained with Go's embedded codecs. Other formats are intentionally copied unchanged and the UI says so.
- If Windows `C:\msys64\mingw64\bin\gcc.exe` or `objdump.exe` is absent on the runner, add `msys2/setup-msys2@v2` with `mingw-w64-x86_64-gcc` and prepend `C:\msys64\mingw64\bin`; this changes CI only, never end-user requirements.
- If Fyne's built-in macOS universal packaging fails, build the thin binaries with `GOARCH=amd64` and `GOARCH=arm64`, `lipo -create` them, replace `ThemeCompressor.app/Contents/MacOS/theme-compressor`, re-sign ad-hoc, then zip. Same artifact contract.
- If GitHub Actions cannot run (quota/permission), stop and report the missing CI proof; never substitute a fake/local binary claim.
