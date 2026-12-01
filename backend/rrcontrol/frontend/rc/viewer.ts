// Lazy chunk: rrweb replayer + remote-control event capture.
import { Replayer } from 'rrweb';
import { debugLog, loggingEnabled } from '../log';

export type Viewer = {
  addEvent(event: any): void;
  destroy(): void;
};

export function createViewer(
  root: HTMLElement,
  opts: { canControl: boolean; onControl: (control: any) => void },
): Viewer {
  root.innerHTML = '';
  const replayer = new Replayer([], {
    root,
    liveMode: true,
    useVirtualDom: false,
    // rrweb pauses CSS animations in live mode by default (it adds
    // `rrweb-paused` and an `animation-play-state: paused !important` rule).
    // Pages use fade-in animations for popovers/dropdowns that start at
    // opacity: 0, so they would never become visible in the mirror.
    pauseAnimation: false,
    mouseTail: false,
    showDebug: loggingEnabled(),
    showWarning: loggingEnabled(),
    logger: {
      log: (...args: any[]) => {
        if (!loggingEnabled()) return;
        if (args.some((arg) => typeof arg === 'string' && arg.includes('not found'))) {
          console.error('target not found', ...args);
        } else {
          console.log(...args);
        }
      },
      warn: (...args: any[]) => {
        if (!loggingEnabled()) return;
        if (args.some((arg) => typeof arg === 'string' && arg.includes('not found'))) {
          console.error('target not found', ...args);
        } else {
          console.warn(...args);
        }
      },
    },
  });
  replayer.startLive();
  replayer.enableInteract();
  (window as any).__rrwebReplayer = replayer;

  let capture: AbortController | null = null;

  // A full snapshot rebuild calls document.open(), which drops listeners.
  // Re-install capture every time rrweb rebuilds, on the iframe window.
  const attach = () => {
    capture?.abort();
    capture = null;
    if (!opts.canControl) return;
    const win = replayer.iframe.contentWindow;
    if (!win) return;
    const ac = new AbortController();
    capture = ac;
    attachControlCapture(replayer, win, opts.onControl, ac.signal);
  };

  // rrweb sometimes removes the dialog's `open` attribute before it removes
  // the modal/top-layer state. The clone then looks closed but still makes the
  // rest of the replay document inert, so subsequent clicks never hit the page.
  // A real close() is a no-op once `open` is already false; show()+close()
  // clears the stale top layer.
  const dialogStates = () => {
    const doc = replayer.iframe.contentDocument;
    if (!doc) return [];
    return Array.from(doc.querySelectorAll('dialog')).map((node) => {
      const dialog = node as HTMLDialogElement;
      return {
        id: dialog.id || null,
        open: dialog.open,
        modal: dialog.matches(':modal'),
        display: getComputedStyle(dialog).display,
      };
    });
  };
  const fixStaleModals = () => {
    const doc = replayer.iframe.contentDocument;
    if (!doc) return;
    for (const node of Array.from(doc.querySelectorAll('dialog'))) {
      const dialog = node as HTMLDialogElement;
      if (dialog.open || !dialog.matches(':modal')) continue;
      try {
        dialog.show();
        dialog.close();
        debugLog('[rrweb-remote-access] cleared stale dialog', dialog.id || null);
      } catch (error) {
        console.error('[rrweb-remote-access] stale dialog fix failed', {
          id: dialog.id || null,
          error: String(error),
        });
      }
    }
  };
  const onEventCast = (event: any) => {
    if (event?.type !== 3 || event.data?.source !== 0) return;
    const doc = replayer.iframe.contentDocument;
    const counter = doc?.getElementById('counter')?.textContent ?? null;
    const data = event.data || {};
    debugLog('[rrweb-remote-access] mutation cast', JSON.stringify({
      ts: event.timestamp,
      counter,
      texts: (data.texts || []).map((x: any) => x.id),
      attrs: (data.attributes || []).map((x: any) => x.id),
      adds: (data.adds || []).map((x: any) => ({ parentId: x.parentId, id: x.node?.id, text: x.node?.textContent })),
      removes: (data.removes || []).map((x: any) => ({ parentId: x.parentId, id: x.id })),
    }));
    const before = dialogStates();
    if (before.length) debugLog('[rrweb-remote-access] dialogs before mutation fix', JSON.stringify(before));
    fixStaleModals();
    const after = dialogStates();
    if (after.length) debugLog('[rrweb-remote-access] dialogs after mutation fix', JSON.stringify(after));
  };

  replayer.on('fullsnapshot-rebuilded', (event: any) => {
    const doc = replayer.iframe.contentDocument;
    debugLog('[rrweb-remote-access] fullsnapshot rebuilt', JSON.stringify({
      ts: event?.timestamp,
      counter: doc?.getElementById('counter')?.textContent ?? null,
      mirrorCounter: replayer.getMirror().getNode(304)?.textContent ?? null,
    }));
    attach();
  });
  replayer.on('event-cast', onEventCast);
  attach();

  return {
    addEvent(event: any) {
      replayer.addEvent(event);
    },
    destroy() {
      capture?.abort();
      replayer.off('fullsnapshot-rebuilded', attach);
      replayer.off('event-cast', onEventCast);
      try {
        replayer.destroy();
      } catch {
        /* already gone */
      }
      root.innerHTML = '';
    },
  };
}

function nodeId(replayer: Replayer, target: EventTarget | null): number | undefined {
  // Nodes inside the replayer iframe belong to another realm, so instanceof
  // checks against the parent window's Node constructor do not work.
  if (!target || typeof (target as any).nodeType !== 'number') return undefined;
  try {
    const id = replayer.getMirror().getId(target as Node);
    return typeof id === 'number' ? id : undefined;
  } catch {
    return undefined;
  }
}

function attachControlCapture(
  replayer: Replayer,
  win: Window,
  send: (control: any) => void,
  signal: AbortSignal,
): void {
  const opts = { capture: true, signal };

  // Pointer down/up must be real separate events, not a click. Otherwise a
  // press-and-hold handler on the real page sees down+up immediately and never
  // reaches its hold threshold. Remember the down target so the up still goes
  // to that element even if the mouse left it (native pointer capture would).
  const pressed = new Map<number, number | undefined>();
  for (const type of ['pointerdown', 'pointerup', 'pointercancel'] as const) {
    win.addEventListener(
      type,
      (e) => {
        const pe = e as PointerEvent;
        let id = nodeId(replayer, pe.target);
        if (type === 'pointerdown') {
          pressed.set(pe.pointerId, id);
        } else {
          id = pressed.get(pe.pointerId) ?? id;
          pressed.delete(pe.pointerId);
        }
        send({
          kind: type,
          id,
          x: pe.clientX,
          y: pe.clientY,
          button: pe.button,
          buttons: pe.buttons,
          pointerId: pe.pointerId,
          pointerType: pe.pointerType,
        });
      },
      opts,
    );
  }

  // Pointer moves drive custom drag gestures (e.g. pointer-gesture tab
  // reordering) that listen on the window, not the click stream. Forward them
  // only while a button is held and coalesce to one send per animation frame
  // so a drag does not flood the socket.
  let moveFrame = 0;
  let pendingMove: PointerEvent | null = null;
  win.addEventListener(
    'pointermove',
    (e) => {
      const pe = e as PointerEvent;
      if (!pressed.has(pe.pointerId) && pe.buttons === 0) return;
      pendingMove = pe;
      if (moveFrame) return;
      moveFrame = win.requestAnimationFrame(() => {
        moveFrame = 0;
        const ev = pendingMove;
        pendingMove = null;
        if (!ev || signal.aborted) return;
        send({
          kind: 'pointermove',
          id: nodeId(replayer, ev.target),
          x: ev.clientX,
          y: ev.clientY,
          button: ev.button,
          buttons: ev.buttons,
          pointerId: ev.pointerId,
          pointerType: ev.pointerType,
        });
      });
    },
    opts,
  );

  win.addEventListener(
    'click',
    (e) => {
      const me = e as MouseEvent;
      const target = me.target as Element | null;
      // Never let the clone navigate/submit on its own; the real page does that.
      if (target && target.closest && target.closest('a[href],button[type="submit"],input[type="submit"]')) {
        me.preventDefault();
      }
      send({
        kind: 'click',
        id: nodeId(replayer, me.target),
        x: me.clientX,
        y: me.clientY,
      });
    },
    opts,
  );

  for (const type of ['dragstart', 'dragenter', 'dragover', 'dragleave', 'drop', 'dragend']) {
    win.addEventListener(
      type,
      (e) => {
        const de = e as DragEvent;
        // The replay iframe suppresses page scripts, so its drop targets cannot
        // cancel dragover themselves to signal that they accept a drop.
        if (type === 'dragover') de.preventDefault();
        const transfer = de.dataTransfer;
        const data: Record<string, string> = {};
        if (type === 'dragstart' && transfer) {
          for (const format of Array.from(transfer.types)) {
            try {
              data[format] = transfer.getData(format);
            } catch {
              /* some data-transfer formats are not readable */
            }
          }
        }
        send({
          kind: type,
          id: nodeId(replayer, de.target),
          x: de.clientX,
          y: de.clientY,
          data,
          effectAllowed: transfer?.effectAllowed,
          dropEffect: transfer?.dropEffect,
        });
      },
      { signal },
    );
  }

  const sendValue = (e: Event, kind: string) => {
    const t = e.target as any;
    if (!t) return;
    send({
      kind,
      id: nodeId(replayer, t),
      value: t.value ?? t.textContent ?? '',
      checked: !!t.checked,
    });
  };

  win.addEventListener('input', (e) => sendValue(e, 'input'), opts);
  win.addEventListener('change', (e) => sendValue(e, 'change'), opts);

  // focus/blur do not bubble, so listen in the capture phase. The real page
  // must focus the same field or React onFocus/onBlur and Enter-to-submit
  // handlers never run.
  for (const type of ['focus', 'blur'] as const) {
    win.addEventListener(
      type,
      (e) => {
        const id = nodeId(replayer, e.target);
        if (id === undefined) return;
        send({ kind: type, id });
      },
      opts,
    );
  }

  win.addEventListener(
    'keydown',
    (e) => {
      const k = e as KeyboardEvent;
      send({
        kind: 'key',
        id: nodeId(replayer, k.target),
        key: k.key,
        code: k.code,
        keyCode: k.keyCode,
        ctrlKey: k.ctrlKey,
        shiftKey: k.shiftKey,
        altKey: k.altKey,
        metaKey: k.metaKey,
      });
    },
    opts,
  );

  win.addEventListener(
    'scroll',
    (e) => {
      const doc = win.document;
      const t = e.target as any;
      const isDoc = t === doc || t === doc.documentElement || t === doc.body || t === win;
      send({
        kind: 'scroll',
        id: isDoc ? undefined : nodeId(replayer, t),
        x: isDoc ? win.scrollX : t.scrollLeft,
        y: isDoc ? win.scrollY : t.scrollTop,
      });
    },
    opts,
  );
}
