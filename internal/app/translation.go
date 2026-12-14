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

	"SnipGlyph/internal/ai"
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

type aiTranslateEngine struct {
	name   string
	client *ai.Client
}

func (e *aiTranslateEngine) Name() string { return e.name }

func (e *aiTranslateEngine) Translate(ctx context.Context, req translate.Request, partial func(string)) (translate.Result, error) {
	from := string(req.From)
	if from == "" {
		from = "auto"
	}
	to := string(req.To)
	if to == "" {
		to = "zh-Hans"
	}
	out, err := e.client.TranslateTextStream(ctx, req.Text, from, to, partial)
	if err != nil {
		return translate.Result{}, err
	}
	return translate.Result{Text: out, From: req.From}, nil
}

// buildEngines creates the configured engines (Index-Translate, Google Translate,
// Baidu, the OpenAI-compatible LLM with SSE streaming, and Youdao) and returns any
// configuration problems.
func (a *App) buildEngines() []string {
	a.engines, a.engineIDs = nil, nil
	t := a.cfg.Translate
	var problems []string
	if t.Index.Enabled {
		hc, err := netx.Client(t.Baidu.Proxy)
		if err != nil {
			problems = append(problems, i18n.Trf("Index-Translate 的代理设置有误：%s", err.Error()))
		} else {
			a.engines = append(a.engines, &translate.IndexTranslate{BaseURL: t.Index.BaseURL, Model: t.Index.Model, HTTP: hc})
			a.engineIDs = append(a.engineIDs, "index")
		}
	}
	if t.Google.Enabled {
		hc, err := netx.Client(t.Baidu.Proxy)
		if err != nil {
			problems = append(problems, i18n.Trf("Google 翻译的代理设置有误：%s", err.Error()))
		} else {
			a.engines = append(a.engines, &translate.Google{BaseURL: t.Google.BaseURL, HTTP: hc})
			a.engineIDs = append(a.engineIDs, "google")
		}
	}
	if t.Baidu.Configured() {
		hc, err := netx.Client(t.Baidu.Proxy)
		if err != nil {
			problems = append(problems, fmt.Sprintf(i18n.Current().BaiduProxyBad, err.Error()))
		} else {
			a.engines = append(a.engines, &translate.Baidu{AppID: t.Baidu.AppID, Key: string(t.Baidu.Key), HTTP: hc})
			a.engineIDs = append(a.engineIDs, "baidu")
		}
	}

	ac := a.cfg.Suite.AI
	prov := ai.ProviderKind(ac.Provider)
	if prov == "" {
		prov = ai.ProviderOpenAI
	}
	if prov == ai.ProviderOpenAI && (strings.TrimSpace(string(ac.APIKey)) != "" || ai.IsLocalEndpoint(ac.BaseURL)) {
		baseURL := strings.TrimSpace(ac.BaseURL)
		if baseURL == "" {
			baseURL = ai.DefaultBaseURL
		}
		model := strings.TrimSpace(ac.Model)
		if model == "" {
			model = ai.DefaultModel
		}
		cli := ai.NewClient(ai.Config{
			Provider:        ai.ProviderOpenAI,
			BaseURL:         baseURL,
			APIKey:          string(ac.APIKey),
			Model:           model,
			Proxy:           t.Baidu.Proxy,
			Vision:          ac.Vision,
			DisableVision:   !ac.Vision,
			ReasoningEffort: ac.ReasoningEffort,
			MaxConcurrency:  ac.MaxConcurrency,
		})
		a.engines = append(a.engines, &aiTranslateEngine{
			name:   "AI (" + model + ")",
			client: cli,
		})
		a.engineIDs = append(a.engineIDs, "ai")
	} else if prov == ai.ProviderYoudao && strings.TrimSpace(ac.AppID) != "" && strings.TrimSpace(string(ac.AppSecret)) != "" {
		cli := ai.NewClient(ai.Config{
			Provider:  ai.ProviderYoudao,
			AppID:     ac.AppID,
			AppSecret: string(ac.AppSecret),
			Proxy:     t.Baidu.Proxy,
		})
		a.engines = append(a.engines, &aiTranslateEngine{
			name:   i18n.Tr("有道翻译"),
			client: cli,
		})
		a.engineIDs = append(a.engineIDs, "youdao")
	}

	defIdx := slices.Index(a.engineIDs, t.Engine)
	if defIdx < 0 && t.Engine == "ai" {
		defIdx = slices.Index(a.engineIDs, "youdao")
	}
	a.defaultEngine = max(0, defIdx)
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
		Title:             title,
		Anchor:            anchor,
		Engines:           names,
		Engine:            a.defaultEngine,
		TargetLang:        translate.Lang(strings.TrimSpace(a.cfg.Translate.TargetLang)),
		OnTranslate:       func(text string, engine int) { a.translateWithTarget(s, text, engine, "") },
		OnTranslateTarget: func(text string, engine int, target translate.Lang) { a.translateWithTarget(s, text, engine, target) },
		OnOpenMain:        a.openWorkspaceTranslate,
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

// translate starts translating text in s with automatic target direction. UI thread.
func (a *App) translate(s *session, text string, engine int) {
	a.translateWithTarget(s, text, engine, "")
}

func (a *App) translateWithTarget(s *session, text string, engine int, overrideTarget translate.Lang) {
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
	var to translate.Lang
	if overrideTarget != "" && overrideTarget != translate.Auto {
		to = overrideTarget
	} else {
		_, to = translate.Direction(src, translate.Lang(a.cfg.Translate.TargetLang))
	}
	from := translate.Auto

	if s.cancel != nil {
		s.cancel()
	}
	s.seq++
	seq := s.seq
	ctx, cancel := context.WithTimeout(ui.Context(), translateTimeout)
	s.cancel = cancel
	s.popup.SetResultLang(to)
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
	return a.translateWorkspaceStream(ctx, text, engine, "", nil)
}

func (a *App) translateWorkspaceStream(ctx context.Context, text string, engine int, overrideTarget translate.Lang, partial func(string)) (string, string, error) {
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
	var to translate.Lang
	if overrideTarget != "" && overrideTarget != translate.Auto {
		to = overrideTarget
	} else {
		_, to = translate.Direction(text, translate.Lang(targetLang))
	}
	from := translate.Auto
	began := time.Now()
	res, err := eng.Translate(ctx, translate.Request{Text: text, From: from, To: to}, partial)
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
