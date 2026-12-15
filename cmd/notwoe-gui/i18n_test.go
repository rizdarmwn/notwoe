package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/rizdarmwn/notwoe"
	"github.com/rizdarmwn/notwoe/cmd/notwoe-gui/locales"
)

// Every shipped language renders the initial view in that language
// (via the tester's locale, which the catalogs follow).
func TestViewLanguages(t *testing.T) {
	cases := map[string]struct{ tagline, write string }{
		"id":      {"Tulis ISO ke drive, dalam mode Windows atau mode DD.", "Tulis…"},
		"zh-Hans": {"将 ISO 写入驱动器，可使用 Windows 模式或 DD 模式。", "写入…"},
		"zh-Hant": {"將 ISO 寫入磁碟，可使用 Windows 模式或 DD 模式。", "寫入…"},
		"ja":      {"ISO をドライブに書き込みます。Windows モードまたは DD モードで。", "書き込み…"},
		"ru":      {"Записывайте ISO на носители в режиме Windows или DD.", "Записать…"},
		"ar":      {"اكتب ملفات ISO على الأقراص، إما في وضع Windows أو وضع DD.", "كتابة…"},
		"de":      {"Schreiben Sie ISOs auf Laufwerke, im Windows-Modus oder im DD-Modus.", "Schreiben…"},
		"es":      {"Escribe ISOs en unidades, en modo Windows o en modo DD.", "Escribir…"},
		"fr":      {"Écrivez des ISO sur des lecteurs, en mode Windows ou en mode DD.", "Écrire…"},
	}
	for tag, want := range cases {
		t.Run(tag, func(t *testing.T) {
			a := newTestApp(makeSparseFile(t, 1024), 1024, nil)
			tt := ui.NewTester(a.view, 760, 720)
			tt.SetLocale(tag)
			defer tt.SetLocale("") // catalogs follow the tester locale; restore English for other tests
			tt.Frame()
			if !tt.HasText(want.tagline) {
				t.Errorf("tagline in %s missing %q; texts=%q", tag, want.tagline, tt.Texts())
			}
			if !tt.HasText(want.write) {
				t.Errorf("write button in %s missing %q; texts=%q", tag, want.write, tt.Texts())
			}
			if tt.HasText("Write ISOs to drives, either in Windows mode or DD mode.") {
				t.Errorf("English tagline still shown in %s", tag)
			}
			checkClean(t, tt)
		})
	}
}

// Switching language mid-session re-renders event-time strings that
// were materialized earlier: the auto-select announcement (the
// wrong-device safety message) must not stay in English.
func TestViewLanguageSwitchRerendersStatus(t *testing.T) {
	a, tt, _, devicePath := confirmDialogSetup(t)
	tt.SetLocale("en")
	defer tt.SetLocale("")
	waitFor(t, tt, "auto-selected announcement (en)", func() bool {
		return tt.HasText("Auto-selected device:")
	})
	tt.SetLocale("id")
	waitFor(t, tt, "auto-selected announcement (id)", func() bool {
		return tt.HasText("Perangkat yang dipilih otomatis:") && !tt.HasText("Auto-selected device:")
	})
	if !strings.Contains(a.statusText(), devicePath) {
		t.Errorf("re-rendered status lacks the device path: %q", a.statusText())
	}
	checkClean(t, tt)
}

// The layout stays usable at the minimum window width in the longest
// and RTL languages: the Write button remains inside the window.
func TestViewMinWidthLanguages(t *testing.T) {
	for _, tag := range []string{"ru", "ar"} {
		t.Run(tag, func(t *testing.T) {
			a := newTestApp(makeSparseFile(t, 1024), 1024, nil)
			tt := ui.NewTester(a.view, 400, 480)
			tt.SetLocale(tag)
			defer tt.SetLocale("")
			tt.Frame()
			write := locales.In(tag).WriteButton()
			r, ok := tt.Find(write)
			if !ok {
				t.Fatalf("Write button %q not found at 400px; texts=%q", write, tt.Texts())
			}
			if r.X+r.W > 400 || r.X < 0 {
				t.Errorf("Write button rect %+v escapes the 400px window", r)
			}
			checkClean(t, tt)
		})
	}
}

// The elevated helper round-trip carries the app's language in the
// request and structured lead/verified fields in the result, so the
// GUI renders the success lead itself instead of parsing English text.
func TestRunElevatedHelperLocalePlumbing(t *testing.T) {
	orig := startElevatedHelper
	defer func() { startElevatedHelper = orig }()
	gotLocale := make(chan string, 1)
	startElevatedHelper = func(reqFile, progFile, password string) (func() error, bool, error) {
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			data, err := os.ReadFile(reqFile)
			if err == nil {
				var hreq helperRequest
				if json.Unmarshal(data, &hreq) == nil {
					gotLocale <- hreq.Locale
				} else {
					gotLocale <- ""
				}
			} else {
				gotLocale <- ""
			}
			_ = os.WriteFile(progFile, []byte("{\"finished\":true,\"result\":\"Selesai. Menulis.\",\"leadKind\":\"ddVerified\",\"verified\":true}\n"), 0o644)
		}()
		wait := func() error { <-wrote; return nil }
		return wait, true, nil
	}
	a := newApp()
	out, err := a.runElevatedHelper(writeRequest{imagePath: "x.iso", devicePath: "y.img"}, "pw", nil)
	if err != nil {
		t.Fatalf("runElevatedHelper err=%v", err)
	}
	if out.text != "Selesai. Menulis." || out.leadKind != "ddVerified" || !out.verified {
		t.Errorf("opResult=%+v, want the helper's structured fields", out)
	}
	if loc := <-gotLocale; loc != mygo.App.Locale() {
		t.Errorf("helper request locale=%q, want the app locale %q", loc, mygo.App.Locale())
	}
}

// Sizes format numbers in the shown language (decimal separator and
// digits), matching notwoe.FormatBytes in English.
func TestGuiFormatBytesLocalized(t *testing.T) {
	a := newTestApp(makeSparseFile(t, 1024), 1024, nil)
	tt := ui.NewTester(a.view, 760, 720)
	tt.SetLocale("ru")
	defer tt.SetLocale("")
	if got := guiFormatBytes(1536); got != "1,5 KiB" {
		t.Errorf("ru guiFormatBytes(1536)=%q, want %q", got, "1,5 KiB")
	}
	if got := guiFormatBytes(512); got != "512 B" {
		t.Errorf("ru guiFormatBytes(512)=%q", got)
	}
	tt.SetLocale("ar-EG") // bare "ar" formats with Latin digits per CLDR; ar-EG uses Arabic-Indic
	if got := guiFormatBytes(1536); !strings.Contains(got, "KiB") || strings.ContainsAny(got, "0123456789") {
		t.Errorf("ar-EG guiFormatBytes(1536)=%q, want Arabic-Indic digits", got)
	}
	tt.SetLocale("en")
	if got := guiFormatBytes(1536); got != "1.5 KiB" {
		t.Errorf("en guiFormatBytes(1536)=%q, want %q", got, "1.5 KiB")
	}
	checkClean(t, tt)
}

// Typed backend errors render through the catalogs at the GUI
// boundary; unknown errors pass through untouched.
func TestMapLibError(t *testing.T) {
	a := newTestApp(makeSparseFile(t, 1024), 1024, nil)
	tt := ui.NewTester(a.view, 760, 720)
	tt.SetLocale("id")
	defer tt.SetLocale("")
	err := mapLibError(&notwoe.DeviceTooSmallError{Size: 1536})
	if !strings.Contains(err.Error(), "perangkat terlalu kecil (1,5 KiB)") {
		t.Errorf("mapped device-too-small = %q", err.Error())
	}
	err = mapLibError(&notwoe.LayoutTooSmallError{Single: true, Needed: 8 << 30, Size: 4 << 30})
	if !strings.Contains(err.Error(), "terlalu kecil") || !strings.Contains(err.Error(), "8,0 GiB") {
		t.Errorf("mapped layout-too-small = %q", err.Error())
	}
	err = mapLibError(&notwoe.NotWindowsImageError{InstallImage: "install.wim", Repair: true})
	if !strings.Contains(err.Error(), "bukan") && !strings.Contains(err.Error(), "tidak terlihat") {
		t.Errorf("mapped not-windows(repair) = %q", err.Error())
	}
	plain := fmt.Errorf("plain failure")
	if got := mapLibError(plain); got != plain {
		t.Errorf("untyped error modified: %v", got)
	}
	checkClean(t, tt)
}

// The footer carries the language picker, labelled in the current
// language and offering the system choice by default.
func TestViewLanguagePicker(t *testing.T) {
	a := newTestApp(makeSparseFile(t, 1024), 1024, nil)
	tt := ui.NewTester(a.view, 760, 720)
	tt.Frame()
	if !tt.HasText("Language") {
		t.Errorf("language picker label missing; texts=%q", tt.Texts())
	}
	if got := a.langChoice.Peek(); got != "" {
		t.Errorf("langChoice=%q before the app runs, want \"\" (system)", got)
	}
	checkClean(t, tt)
}

// Catalog messages format placeholders and plural forms per language.
func TestLocalesMessages(t *testing.T) {
	if got := locales.In("id").FilesCount(3); got != "3 berkas" {
		t.Errorf("id FilesCount(3)=%q", got)
	}
	if got := locales.In("zh-Hans").FilesCount(1); got != "1 个文件" {
		t.Errorf("zh FilesCount(1)=%q", got)
	}
	if got := locales.In("ja").FilesCount(2); got != "2 ファイル" {
		t.Errorf("ja FilesCount(2)=%q", got)
	}
	for n, want := range map[int]string{1: "1 файл", 2: "2 файла", 5: "5 файлов", 21: "21 файл", 25: "25 файлов"} {
		if got := locales.In("ru").FilesCount(n); got != want {
			t.Errorf("ru FilesCount(%d)=%q want %q", n, got, want)
		}
	}
	for n, want := range map[int]string{0: "لا ملفات", 1: "ملف واحد", 2: "ملفان", 3: "3 ملفات", 11: "11 ملفًا"} {
		if got := locales.In("ar").FilesCount(n); got != want {
			t.Errorf("ar FilesCount(%d)=%q want %q", n, got, want)
		}
	}
	if got := locales.In("id").ReadinessReady("ubuntu.iso", "/dev/sdb", "DD"); got != "Siap: ubuntu.iso → /dev/sdb (mode DD)" {
		t.Errorf("id ReadinessReady=%q", got)
	}
	if got := locales.In("ru").BulkReadinessReady(5, "ubuntu.iso", "DD"); got != "Готово: ubuntu.iso → 5 устройств (режим DD)" {
		t.Errorf("ru BulkReadinessReady=%q", got)
	}
}

// Library phase names translate through the catalogs in the tester
// locale; unknown phases pass through unchanged.
func TestTranslatePhase(t *testing.T) {
	a := newTestApp(makeSparseFile(t, 1024), 1024, nil)
	tt := ui.NewTester(a.view, 760, 720)
	tt.SetLocale("id")
	defer tt.SetLocale("")
	tt.Frame()
	if got := translatePhase("Verifying (SHA-256 read-back)"); got != "Memverifikasi (pembacaan balik SHA-256)" {
		t.Errorf("id phase=%q", got)
	}
	if got := translatePhase("Writing data partition (exFAT)"); got != "Menulis partisi data (exFAT)" {
		t.Errorf("id data phase=%q", got)
	}
	if got := translatePhase("Flash integrity check: reading back (pass 2/3)"); got != "Pemeriksaan integritas flash: membaca kembali (lintasan 2/3)" {
		t.Errorf("id integrity phase=%q", got)
	}
	if got := translatePhase("Some future phase"); got != "Some future phase" {
		t.Errorf("unknown phase modified: %q", got)
	}
	checkClean(t, tt)
}
