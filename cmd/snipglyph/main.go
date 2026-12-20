// Command snipglyph is the SnipGlyph tray application.
package main

//go:generate go run github.com/tc-hib/go-winres@v0.3.3 make --in ../../winres/winres.json --out rsrc --arch amd64

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/app"
	"SnipGlyph/internal/appdir"
	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/instance"
	"SnipGlyph/internal/logging"
	"SnipGlyph/internal/mcpserver"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/script"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/updater"
	"SnipGlyph/internal/winclip"
)

var version = "dev" // set with -ldflags "-X main.version=..."

// workerFlag makes the binary act as the OCR worker process. The worker
// is the same executable so that OneOCR, its ~150 MB and any crash in it stay
// out of the tray process.
const (
	workerFlag     = "--ocr-worker"
	mcpServerFlag  = "--mcp-server"
	portableFlag   = "--portable"
	backgroundFlag = "--background"
	pinFileFlag    = "--pin-file"
	viewFlag       = "--view"
	fullscreenFlag = "--fullscreen"
	newWindowFlag  = "--new-window"
	slideshowFlag  = "--slideshow"
	waitPIDFlag    = "--wait-pid"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == mcpServerFlag {
		os.Exit(runMCPServer())
	}
	if len(os.Args) >= 3 && os.Args[1] == workerFlag {
		// --ocr-worker <cache dir> [<OneOCR dir> [<engine>]]
		var customDir, engine string
		if len(os.Args) >= 4 {
			customDir = os.Args[3]
		}
		if len(os.Args) >= 5 {
			engine = os.Args[4]
		}
		os.Exit(runWorker(os.Args[2], customDir, engine))
	}
	var cli cliArgs
	for i := 1; i < len(os.Args); i++ {
		arg := os.Args[i]
		switch arg {
		case portableFlag, "-portable":
			cli.portable = true
		case backgroundFlag, "-background", "--silent", "-silent":
			cli.background = true
		case pinFileFlag:
			if i+1 < len(os.Args) {
				i++
				if os.Args[i] != "" {
					cli.pinFiles = append(cli.pinFiles, os.Args[i])
				}
			}
		case viewFlag, "-view":
			cli.viewOpen = true
			if i+1 < len(os.Args) && os.Args[i+1] != "" && !strings.HasPrefix(os.Args[i+1], "-") {
				i++
				cli.viewFiles = append(cli.viewFiles, os.Args[i])
			}
		case fullscreenFlag, "-fullscreen":
			cli.viewFullscreen = true
		case newWindowFlag, "-new-window":
			cli.viewNewWindow = true
		case slideshowFlag, "-slideshow":
			cli.viewSlideshow = true
		case waitPIDFlag:
			if i+1 < len(os.Args) {
				i++
				if pid, err := strconv.Atoi(os.Args[i]); err == nil && pid > 0 {
					updater.WaitForPIDExit(pid, 8000)
				}
			}
		case "-r", "--run":
			if i+1 < len(os.Args) {
				i++
				cli.scriptInline = os.Args[i]
			}
		case "-f", "--file":
			if i+1 < len(os.Args) {
				i++
				cli.scriptFile = os.Args[i]
			}
		default:
			if arg != "" && !strings.HasPrefix(arg, "-") {
				cli.viewOpen = true
				cli.viewFiles = append(cli.viewFiles, arg)
			}
		}
	}
	os.Exit(run(cli))
}

// runWorker serves OCR over stdin/stdout; logs go to stderr, which the
// parent forwards into its own log.
// runMCPServer serves zero-port MCP JSON-RPC 2.0 over stdin/stdout, forwarding each
// tool call to the running SnipGlyph instance via current-user Named Pipe IPC.
func runMCPServer() int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := mcpserver.RunStdio(os.Stdin, os.Stdout, version, mcpserver.NamedPipeDispatcher()); err != nil {
		slog.Error("mcp server", "err", err)
		return 1
	}
	return 0
}

func runWorker(cacheDir, customDir, engine string) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := ocr.ServeWorkerWith(os.Stdin, os.Stdout, ocr.WorkerOptions{
		CacheDir:  cacheDir,
		CustomDir: customDir,
		Engine:    engine,
	}); err != nil {
		slog.Error("ocr worker", "err", err)
		return 1
	}
	return 0
}

type cliArgs struct {
	portable       bool
	background     bool
	scriptInline   string
	scriptFile     string
	pinFiles       []string
	viewOpen       bool
	viewFiles      []string
	viewFullscreen bool
	viewNewWindow  bool
	viewSlideshow  bool
}

func run(cli cliArgs) int {
	forcePortable := cli.portable
	background := cli.background
	i18n.Set(i18n.Auto)
	tr := i18n.Current()

	release, err := instance.Acquire("SnipGlyph")
	if errors.Is(err, instance.ErrRunning) {
		// Forward structured --view, --pin-file, or CLI -r / -f requests over Named Pipe IPC.
		if cli.viewOpen || len(cli.viewFiles) > 0 {
			resp, ipcErr := script.SendIPCRequest(script.IPCRequest{
				ViewFiles:      cli.viewFiles,
				ViewOpen:       true,
				ViewFullscreen: cli.viewFullscreen,
				ViewNewWindow:  cli.viewNewWindow,
				ViewSlideshow:  cli.viewSlideshow,
			})
			if ipcErr != nil || !resp.OK {
				return 1
			}
			return 0
		}
		if len(cli.pinFiles) > 0 {
			resp, ipcErr := script.SendIPCRequest(script.IPCRequest{PinFiles: cli.pinFiles})
			if ipcErr != nil || !resp.OK {
				return 1
			}
			return 0
		}
		if cli.scriptInline != "" || cli.scriptFile != "" {
			resp, ipcErr := script.SendIPCRequest(script.IPCRequest{InlineCode: cli.scriptInline, FilePath: cli.scriptFile})
			if ipcErr != nil || !resp.OK {
				return 1
			}
			return 0
		}
		if background {
			return 0
		}
		if !ui.SignalExisting() {
			messageBox(tr.AlreadyRunning, windows.MB_ICONINFORMATION)
		}
		return 0
	}
	if err != nil {
		return fatal(tr.FatalSingleInstance, err)
	}
	defer release()
	defer winclip.CleanupTempFiles()

	exe, err := os.Executable()
	if err != nil {
		return fatal(tr.FatalExePath, err)
	}
	updater.CleanupOldBinary(exe)
	portable := appdir.IsPortable(exe, forcePortable)
	paths, err := appdir.Resolve(exe, portable)
	if err != nil {
		return fatal(tr.FatalDataDir, err)
	}
	logFile, err := logging.OpenRotating(paths.LogDir, "snipglyph.log")
	if err != nil {
		return fatal(tr.FatalLogFile, err)
	}
	defer logFile.Close()
	// A GUI-subsystem binary has no visible stderr; send runtime crashes to the active rotating log.
	logFile.BindCrashOutput()
	slog.SetDefault(slog.New(slog.NewTextHandler(logFile, nil)))
	slog.Info("starting", "version", version, "pid", os.Getpid(),
		"portable", paths.Portable, "config_dir", paths.ConfigDir, "data_dir", paths.DataDir)

	autostartArgs := []string{backgroundFlag}
	if forcePortable {
		autostartArgs = append([]string{portableFlag}, autostartArgs...)
	}
	err = app.Run(app.Options{
		Version:               version,
		Portable:              paths.Portable,
		StartInBackground:     background,
		ConfigPath:            filepath.Join(paths.ConfigDir, config.FileName),
		ConfigDir:             paths.ConfigDir,
		DataDir:               paths.DataDir,
		LogDir:                paths.LogDir,
		StartupScriptInline:   cli.scriptInline,
		StartupScriptFile:     cli.scriptFile,
		StartupPinFiles:       cli.pinFiles,
		StartupViewOpen:       cli.viewOpen,
		StartupViewFiles:      cli.viewFiles,
		StartupViewFullscreen: cli.viewFullscreen,
		StartupViewSlideshow:  cli.viewSlideshow,
		HistoryPath:           filepath.Join(paths.DataDir, history.FileName),
		ClipboardPath:         filepath.Join(paths.DataDir, cliphist.FileName),
		Exe:                   exe,
		AutostartArgs:         autostartArgs,
		OCRWorker: func(customDir, engine string) *exec.Cmd {
			return exec.Command(exe, workerFlag, paths.OCRCacheDir, customDir, engine)
		},
	})
	if err != nil {
		return fatal(i18n.Current().FatalStart, err)
	}
	return 0
}

func fatal(what string, err error) int {
	slog.Error(what, "err", err)
	sep := ": "
	if i18n.Active() == i18n.ZhCN {
		sep = "："
	}
	messageBox(fmt.Sprintf("%s%s%v", what, sep, err), windows.MB_ICONERROR)
	return 1
}

func messageBox(text string, icon uint32) {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString("SnipGlyph")
	windows.MessageBox(0, t, c, windows.MB_OK|icon)
}
