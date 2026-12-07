package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/netx"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/winclip"
)

const translateTimeout = 60 * time.Second

// session is one popup and its translation requests. UI thread only.
type session struct {
	popup   *ui.Popup
	closed  bool
	fromOCR bool               // source text has OCR line breaks to undo
	rec     *record            // its history entry
	seq     int                // bumped per request; stale results are dropped
	cancel  context.CancelFunc // of the request in flight
}

// buildEngines creates the configured engines and returns problems.
// UI thread (or before the message loop starts).
func (a *App) buildEngines() []string {
	a.engines, a.engineIDs = nil, nil
	t := a.cfg.Translate
	var problems []string
	if t.Baidu.Configured() {
		hc, err := netx.Client(t.Baidu.Proxy)
		if err != nil {
			problems = append(problems, fmt.Sprintf(i18n.Current().BaiduProxyBad, err.Error()))
		} else {
			a.engines = append(a.engines, &translate.Baidu{AppID: t.Baidu.AppID, Key: string(t.Baidu.Key), HTTP: hc})
			a.engineIDs = append(a.engineIDs, "baidu")
		}
	}
	a.defaultEngine = max(0, slices.Index(a.engineIDs, t.Engine))
	slog.Info("translation engines", "engines", a.engineIDs, "default", a.defaultEngine)
	return problems
}

// newSession opens a popup for text of the given kind; its translation
// pane opens with the first translation. UI thread.
func (a *App) newSession(title string, anchor image.Rectangle, kind history.Kind) (*session, error) {
	s := &session{
		fromOCR: kind == history.OCR || kind == history.Screenshot,
		rec:     &record{kind: kind},
	}
	names := make([]string, len(a.engines))
	for i, e := range a.engines {
		names[i] = e.Name()
	}
	p, err := ui.NewPopup(ui.PopupOptions{
		Title:       title,
		Anchor:      anchor,
		Engines:     names,
		Engine:      a.defaultEngine,
		OnTranslate: func(text string, engine int) { a.translate(s, text, engine) },
		OnOpenMain:  a.openWorkspaceTranslate,
		OnClose: func() {
			s.closed = true
			s.seq++
			if s.cancel != nil {
				s.cancel()
			}
		},
	})
	if err != nil {
		return nil, err
	}
	s.popup = p
	return s, nil
}

// translate starts translating text in s, superseding any request in
// flight. UI thread.
func (a *App) translate(s *session, text string, engine int) {
	if s.closed {
		return
	}
	if len(a.engines) == 0 {
		s.popup.SetTranslationError(i18n.Current().NoTranslateEngine)
		return
	}
	if engine < 0 || engine >= len(a.engines) {
		engine = a.defaultEngine
	}
	eng := a.engines[engine]
	src := text
	if s.fromOCR {
		src = ocr.Unwrap(text)
	}
	// The guess picks the target; the engine detects the source itself,
	// which beats the guess on, say, Japanese written all in kanji.
	_, to := translate.Direction(src, translate.Lang(a.cfg.Translate.TargetLang))
	from := translate.Auto

	if s.cancel != nil {
		s.cancel()
	}
	s.seq++
	seq := s.seq
	ctx, cancel := context.WithTimeout(ui.Context(), translateTimeout)
	s.cancel = cancel
	s.popup.ShowTranslating(direction(from, to))

	go func() {
		defer cancel()
		began := time.Now()
		res, err := eng.Translate(ctx, translate.Request{Text: src, From: from, To: to}, func(partial string) {
			ui.Post(func() {
				if s.seq == seq {
					s.popup.SetTranslation("", partial)
				}
			})
		})
		slog.Info("translated", "engine", eng.Name(), "runes", utf8.RuneCountInString(src),
			"took", time.Since(began).Round(time.Millisecond), "err", err)
		ui.Post(func() {
			if s.seq != seq {
				return // superseded, or the popup closed
			}
			tr := i18n.Current()
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				s.popup.SetTranslationError(tr.TranslateTimeout)
			case err != nil:
				s.popup.SetTranslationError(fmt.Sprintf(tr.TranslateFailed, err.Error()))
			default:
				if res.From != "" && res.From != translate.Auto {
					from = res.From
				}
				s.popup.SetTranslation(direction(from, to), res.Text)
				a.remember(s.rec, text, res.Text, eng.Name())
			}
		})
	}()
}

// translateWorkspace runs a translation request from the unified Workspace's
// built-in Translate Workbench and records successful results in history.
func (a *App) translateWorkspace(ctx context.Context, text string, engine int) (string, string, error) {
	var eng translate.Engine
	var targetLang string
	ui.Do(func() {
		if len(a.engines) == 0 {
			return
		}
		if engine < 0 || engine >= len(a.engines) {
			engine = a.defaultEngine
		}
		eng = a.engines[engine]
		targetLang = a.cfg.Translate.TargetLang
	})
	if eng == nil {
		return "", "", errors.New(i18n.Current().NoTranslateEngine)
	}
	_, to := translate.Direction(text, translate.Lang(targetLang))
	from := translate.Auto
	began := time.Now()
	res, err := eng.Translate(ctx, translate.Request{Text: text, From: from, To: to}, nil)
	slog.Info("workspace translated", "engine", eng.Name(), "runes", utf8.RuneCountInString(text),
		"took", time.Since(began).Round(time.Millisecond), "err", err)
	if err != nil {
		tr := i18n.Current()
		if errors.Is(err, context.DeadlineExceeded) {
			return direction(from, to), "", errors.New(tr.TranslateTimeout)
		}
		return direction(from, to), "", fmt.Errorf(tr.TranslateFailed, err.Error())
	}
	if res.From != "" && res.From != translate.Auto {
		from = res.From
	}
	dir := direction(from, to)
	ui.Post(func() {
		a.remember(&record{kind: history.Input}, text, res.Text, eng.Name())
	})
	return dir, res.Text, nil
}

func direction(from, to translate.Lang) string {
	src := i18n.Current().AutoDetect
	if from != "" && from != translate.Auto {
		src = from.Name()
	}
	return src + " → " + to.Name()
}

// inputTranslate opens a popup on the cursor's monitor for typed text,
// prefilled with the clipboard text, selected so typing replaces it. It
// does not translate on its own: the clipboard may hold anything.
func (a *App) inputTranslate() {
	anchor := cursorAnchor()
	cctx, ccancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	clip, err := winclip.Text(cctx)
	ccancel()
	if err != nil {
		slog.Warn("read clipboard", "err", err)
	}
	clip = strings.TrimSpace(clip)
	ui.Do(func() {
		tr := i18n.Current()
		s, err := a.newSession("SnipGlyph · "+InputTranslate.String(), anchor, history.Input)
		if err != nil {
			slog.Error("open popup", "err", err)
			a.tray.Warn(InputTranslate.String(), fmt.Sprintf(tr.OpenWindowFailed, err.Error()))
			return
		}
		s.popup.SetSource(clip)
		s.popup.SelectSource()
		switch {
		case len(a.engines) == 0:
			s.popup.SetTranslationError(tr.NoTranslateEngine)
		case clip != "":
			s.popup.SetHint(tr.InputHintPrefilled)
		default:
			s.popup.SetHint(tr.InputHintEmpty)
		}
	})
}
