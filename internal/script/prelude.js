(host => {
  const ask = call => {
    const reply = host(JSON.stringify(call));
    return reply === undefined ? undefined : JSON.parse(reply);
  };
  const run = (op, args) => { ask({ op, ...args }); };
  const int = (v, fallback = 0) => {
    if (v == null) return fallback;
    const n = Math.trunc(Number(v));
    return Number.isSafeInteger(n) ? n : 0;
  };
  const str = (v, fallback = '') => v == null ? fallback : String(v);
  const bool = (v, fallback) => v == null ? fallback : Boolean(v);
  const rect = (x, y, w, h) => ({ x: int(x), y: int(y), w: int(w), h: int(h) });
  const asRect = r => r == null ? rect() : rect(r.x, r.y, r.w, r.h);
  const paths = v => Array.isArray(v) ? v.map(String) : typeof v === 'string' ? [v] : [];
  const command = op => () => run(op);
  const define = (name, value) =>
    Object.defineProperty(globalThis, name, { value, writable: true, enumerable: true, configurable: true });

  define('console', { log: (...args) => run('log', { text: args.map(String).join(' ') }) });

  define('SnipConst', {
    SpRectScreenUnderMouse: 1,
    SpRectAllScreen: 2,
    SpRectWindowUnderMouse: 3,
    SpRectActiveWindow: 4,
    SpRectLastShotRect: 5,
  });

  define('ShotAction', Object.fromEntries([
    'Edit', 'Copy', 'Pin', 'Save', 'QuickSave', 'CopyOcrText', 'Translate', 'OcrTable', 'OcrDocument',
    'LatexRecognition', 'LongShot', 'GifShot', 'WinRoi', 'Print', 'CopyQRCodeText', 'AirDrop', 'ImageEdit', 'Close',
  ].map(name => [name, name])));

  define('snipglyph', {
    genRect: rect,
    genRectUnderCursor: (w, h) => {
      const at = ask({ op: 'cursorPos' });
      return rect(at.x - int(int(w) / 2), at.y - int(int(h) / 2), w, h);
    },
    getSpRect: kind => ask({ op: 'getSpRect', n: int(kind) }),

    screenShot: action => run('screenShot', { text: str(action, 'Edit') }),
    screenShotWithRect: (r, action) => run('screenShotWithRect', { rect: asRect(r), text: str(action, 'Edit') }),
    screenShotAndCopy: () => run('screenShot', { text: 'Copy' }),
    screenShotAndPin: () => run('screenShot', { text: 'Pin' }),
    directScreenShot: (r, action) => run('directScreenShot', { rect: asRect(r), text: str(action, 'Copy') }),
    directScreenShotToPin: r => run('directScreenShot', { rect: asRect(r), text: 'Pin' }),
    setScreenShotRect: r => run('setScreenShotRect', { rect: asRect(r) }),
    setScreenShotRectSize: (w, h) => {
      const last = ask({ op: 'getSpRect', n: 5 });
      run('setScreenShotRect', { rect: rect(last.x, last.y, w, h) });
    },
    switchScreenshotMode: mode => run('switchScreenshotMode', { text: str(mode) }),

    delayScreenShot: (ms, action) => run('delayScreenShot', { n: int(ms, 3000), text: str(action, 'Edit') }),
    delayScreenShotSec: (sec, action) => run('delayScreenShot', { n: int(sec, 3) * 1000, text: str(action, 'Edit') }),
    longScreenShot: r => run('longScreenShot', { rect: asRect(r) }),
    gifScreenShot: r => run('gifScreenShot', { rect: asRect(r) }),
    gifShotPause: command('gifShotPause'),

    pinFromClipBoard: command('pinFromClipboard'),
    pinFromClipboard: command('pinFromClipboard'),
    pinFromFiles: (...args) => { if (args.length) run('pinFromFiles', { paths: paths(args[0]) }); },
    pinFromSelectedFile: command('pinFromSelectedFile'),
    openViewer: (...args) => { if (args.length) run('openViewer', { paths: paths(args[0]) }); },
    restoreLastClosedPin: command('restoreLastClosedPin'),
    closeAllPin: command('closeAllPin'),
    destroyAllPin: command('destroyAllPin'),
    hideOrShowAllPin: command('hideOrShowAllPin'),
    hideOrShowPinsExceptSelected: command('hideOrShowPinsExceptSelected'),
    switchPinGroup: group => run('switchPinGroup', { text: str(group) }),
    trigMousePenetration: command('trigMousePenetration'),
    setAllPinToRoiMode: on => run('setAllPinToRoiMode', { on: bool(on, true) }),
    saveAllPinImageTo: dir => ask({ op: 'saveAllPinImageTo', text: str(dir) }),

    translateClipboard: command('translateClipboard'),
    disableShortcuts: off => run('disableShortcuts', { on: bool(off, true) }),
    moveCursorBy: (dx, dy) => run('moveCursorBy', { rect: rect(dx, dy) }),
    toggleWindowTopmostUnderMouse: () => ask({ op: 'toggleWindowTopmostUnderMouse' }),
    runSystem: cmd => run('runSystem', { text: str(cmd) }),
    runSystemSync: cmd => ask({ op: 'runSystemSync', text: str(cmd) }),
    quit: command('quit'),
  });

  delete globalThis.__host;
})(__host);
