// Lazy chunk: only loaded after a controller starts watching.
import { record } from 'rrweb';
import { debugWarn } from '../log';

let stopFn: (() => void) | null = null;
let activeDragDataTransfer: any = null;

export function startRecording(emit: (event: unknown) => void): void {
  if (stopFn) return;
  stopFn =
    record({
      emit: (event) => emit(event),
      blockClass: 'rrw-block',
      maskAllInputs: false,
      // rrweb masks password values by default. The mirror then shows "***",
      // and the next keystroke sends the masked string back to the real page,
      // corrupting the password (and hiding it from the eye toggle). Remote
      // control must read the concrete value the visitor typed.
      maskInputOptions: { password: false },
      recordCanvas: false,
    }) || null;
}

export function stopRecording(): void {
  if (stopFn) {
    stopFn();
    stopFn = null;
  }
  activeDragDataTransfer = null;
}

export function takeFullSnapshot(): void {
  if (!stopFn) return;
  (record as any).takeFullSnapshot();
}

function nodeById(id: unknown): any {
  if (typeof id !== 'number') return null;
  try {
    return (record as any).mirror.getNode(id);
  } catch {
    return null;
  }
}

function logUnresolvedControlTarget(control: any, fallbackTarget: any = null): void {
  const targetInfo = fallbackTarget && fallbackTarget !== window
    ? controlTargetInfo(fallbackTarget)
    : fallbackTarget === window
      ? 'window'
      : null;
  debugWarn('[rrweb-remote-access] Could not resolve control target ID; event instruction follows', {
    instruction: control,
    id: control.id ?? null,
    idType: typeof control.id,
    x: control.x ?? null,
    y: control.y ?? null,
    scrollX: window.scrollX,
    scrollY: window.scrollY,
    fallbackTarget: targetInfo,
  });
}

export function applyControl(control: any): any {
  if (!control) return { status: 'ignored', reason: 'empty-control' };
  const el = nodeById(control.id);
  switch (control.kind) {
    case 'pointermove': {
      // Resolve by coordinates: window-level drag gestures only need the event
      // to bubble, and the pressed element may be detached once a drag starts.
      const target = document.elementFromPoint(control.x || 0, control.y || 0) || document.body;
      dispatchPointer(target, control);
      return { requestId: control.requestId, kind: control.kind, status: 'dispatched' };
    }
    case 'pointerdown':
    case 'pointerup':
    case 'pointercancel': {
      const fallbackTarget = el ? null : document.elementFromPoint(control.x || 0, control.y || 0);
      if (!el) logUnresolvedControlTarget(control, fallbackTarget);
      const target = el || fallbackTarget;
      if (!target) {
        return {
          requestId: control.requestId,
          kind: control.kind,
          status: 'target-not-found',
          id: control.id ?? null,
        };
      }
      dispatchPointer(target, control);
      return {
        requestId: control.requestId,
        kind: control.kind,
        status: 'dispatched',
        resolvedBy: el ? 'mirror-id' : 'coordinates',
        target: controlTargetInfo(target),
      };
    }
    case 'click': {
      const fallbackTarget = el ? null : document.elementFromPoint(control.x || 0, control.y || 0);
      if (!el) logUnresolvedControlTarget(control, fallbackTarget);
      const target = el || fallbackTarget;
      if (!target) {
        return {
          instruction: control,
          requestId: control.requestId,
          kind: control.kind,
          status: 'target-not-found',
          id: control.id ?? null,
        };
      }
      clickElement(target, control);
      return {
        instruction: control,
        requestId: control.requestId,
        kind: control.kind,
        status: 'dispatched',
        resolvedBy: el ? 'mirror-id' : 'coordinates',
        target: controlTargetInfo(target),
      };
    }
    case 'dragstart':
    case 'dragenter':
    case 'dragover':
    case 'dragleave':
    case 'drop':
    case 'dragend': {
      const fallbackTarget = el ? null : document.elementFromPoint(control.x || 0, control.y || 0);
      if (!el) logUnresolvedControlTarget(control, fallbackTarget);
      const target = el || fallbackTarget;
      if (target) dispatchDrag(target, control);
      return {
        requestId: control.requestId,
        kind: control.kind,
        status: target ? 'dispatched' : 'target-not-found',
        resolvedBy: target ? (el ? 'mirror-id' : 'coordinates') : 'none',
        target: target ? controlTargetInfo(target) : null,
      };
    }
    case 'focus':
    case 'blur':
      if (el && typeof el.focus === 'function') {
        if (control.kind === 'focus') el.focus({ preventScroll: true });
        else el.blur();
        return { requestId: control.requestId, kind: control.kind, status: 'applied', target: controlTargetInfo(el) };
      }
      return { requestId: control.requestId, kind: control.kind, status: 'target-not-found', id: control.id ?? null };
    case 'input':
    case 'change':
      if (el) {
        setValue(el, control);
        return { requestId: control.requestId, kind: control.kind, status: 'applied', target: controlTargetInfo(el) };
      }
      logUnresolvedControlTarget(control);
      return { requestId: control.requestId, kind: control.kind, status: 'target-not-found', id: control.id ?? null };
    case 'key': {
      const fallbackTarget = document.activeElement || document.body;
      if (!el) logUnresolvedControlTarget(control, fallbackTarget);
      const target = el || fallbackTarget;
      dispatchKey(target, control);
      return {
        requestId: control.requestId,
        kind: control.kind,
        status: 'dispatched',
        resolvedBy: el ? 'mirror-id' : 'active-element-fallback',
        target: controlTargetInfo(target),
      };
    }
    case 'scroll':
      if (!el && control.id != null) logUnresolvedControlTarget(control, window);
      scrollElement(el, control);
      return { requestId: control.requestId, kind: control.kind, status: 'applied', target: el ? controlTargetInfo(el) : 'document' };
    default:
      return { requestId: control.requestId, kind: control.kind, status: 'unsupported-kind' };
  }
}

function controlTargetInfo(target: any): Record<string, any> {
  const css = cssLocator(target);
  const xpath = xpathLocator(target);
  return {
    tagName: target.tagName || target.nodeName || null,
    id: target.id || null,
    className: target.getAttribute?.('class') || null,
    isConnected: !!target.isConnected,
    locator: { css, xpath },
    outerHTML: typeof target.outerHTML === 'string' ? target.outerHTML.slice(0, 2000) : null,
  };
}

function cssLocator(target: Element): string | null {
  const doc = target.ownerDocument;
  const view = doc.defaultView as (Window & { CSS?: { escape?: (value: string) => string } }) | null;
  const escape = view?.CSS?.escape || ((value: string) => value.replace(/(^-?\d)|[^a-zA-Z0-9_-]/g, '\\$&'));
  const parts: string[] = [];
  let node: Element | null = target;

  while (node && node !== doc.documentElement) {
    let part = node.tagName.toLowerCase();
    if (node.id) {
      const idSelector = `#${escape(node.id)}`;
      try {
        if (doc.querySelectorAll(idSelector).length === 1) {
          parts.unshift(idSelector);
          break;
        }
      } catch {
        /* continue with a structural selector */
      }
    }
    const siblings = node.parentElement
      ? Array.from(node.parentElement.children).filter((child) => child.tagName === node!.tagName)
      : [];
    if (siblings.length > 1) part += `:nth-of-type(${siblings.indexOf(node) + 1})`;
    parts.unshift(part);
    node = node.parentElement;
  }

  if (parts.length === 0) return target === doc.documentElement ? 'html' : null;
  return `${target === doc.documentElement ? '' : 'html > '}${parts.join(' > ')}`;
}

function xpathLocator(target: Element): string {
  const parts: string[] = [];
  let node: Element | null = target;
  while (node) {
    let index = 1;
    for (let sibling = node.previousElementSibling; sibling; sibling = sibling.previousElementSibling) {
      if (sibling.tagName === node.tagName) index++;
    }
    parts.unshift(`${node.tagName.toLowerCase()}[${index}]`);
    node = node.parentElement;
  }
  return `/${parts.join('/')}`;
}

function clickElement(target: Element, control: any): void {
  const view = target.ownerDocument.defaultView || window;
  const base = {
    bubbles: true,
    cancelable: true,
    composed: true,
    view,
    clientX: control.x || 0,
    clientY: control.y || 0,
    button: control.button ?? 0,
  };
  if (typeof (target as any).click === 'function') (target as any).click();
  else target.dispatchEvent(new MouseEvent('click', base));
}

function dispatchPointer(target: Element, control: any): void {
  const view = (target.ownerDocument.defaultView || window) as any;
  const down = control.kind === 'pointerdown';
  const init = {
    bubbles: true,
    cancelable: true,
    composed: true,
    view,
    clientX: control.x || 0,
    clientY: control.y || 0,
    button: control.button ?? 0,
    buttons: control.buttons ?? (down ? 1 : 0),
    pointerId: control.pointerId ?? 1,
    pointerType: control.pointerType || 'mouse',
    isPrimary: true,
  };
  const proto = view.Element?.prototype;
  const setCapture = proto?.setPointerCapture;
  const releaseCapture = proto?.releasePointerCapture;
  // A synthetic pointer has no active pointerId, so the page's own
  // setPointerCapture()/releasePointerCapture() would throw. We deliver the
  // pointerup to the same mirror target ourselves, so capture is unnecessary.
  if (proto) {
    proto.setPointerCapture = function () {};
    proto.releasePointerCapture = function () {};
  }
  try {
    const Ctor = view.PointerEvent;
    if (Ctor) target.dispatchEvent(new Ctor(control.kind, init));
    else target.dispatchEvent(new Event(control.kind, init));
    const mouseType =
      down ? 'mousedown'
        : control.kind === 'pointerup' ? 'mouseup'
          : control.kind === 'pointermove' ? 'mousemove'
            : null;
    if (mouseType) target.dispatchEvent(new (view.MouseEvent || MouseEvent)(mouseType, init));
  } finally {
    if (proto) {
      if (setCapture === undefined) delete proto.setPointerCapture;
      else proto.setPointerCapture = setCapture;
      if (releaseCapture === undefined) delete proto.releasePointerCapture;
      else proto.releasePointerCapture = releaseCapture;
    }
  }
}

function dispatchDrag(target: any, control: any): void {
  const view = target.ownerDocument.defaultView || window;
  if (control.kind === 'dragstart') {
    activeDragDataTransfer = createDataTransfer(view, control.data);
    if (control.effectAllowed) activeDragDataTransfer.effectAllowed = control.effectAllowed;
  } else if (!activeDragDataTransfer) {
    activeDragDataTransfer = createDataTransfer(view);
  }
  if (control.dropEffect) activeDragDataTransfer.dropEffect = control.dropEffect;

  const init = {
    bubbles: true,
    cancelable: true,
    composed: true,
    view,
    clientX: control.x || 0,
    clientY: control.y || 0,
    dataTransfer: activeDragDataTransfer,
  };
  const DragEventCtor = (view as any).DragEvent;
  if (DragEventCtor) {
    target.dispatchEvent(new DragEventCtor(control.kind, init));
  } else {
    const event = new (view as any).Event(control.kind, init);
    Object.defineProperty(event, 'dataTransfer', { value: activeDragDataTransfer });
    target.dispatchEvent(event);
  }
  if (control.kind === 'dragend') activeDragDataTransfer = null;
}

function createDataTransfer(view: any, data?: Record<string, string>): any {
  let transfer: any;
  try {
    if (view.DataTransfer) transfer = new view.DataTransfer();
  } catch {
    /* use a compatible fallback */
  }
  if (!transfer) transfer = fallbackDataTransfer();
  for (const [format, value] of Object.entries(data || {})) {
    try {
      transfer.setData(format, value);
    } catch {
      /* ignore unsupported transfer formats */
    }
  }
  return transfer;
}

function fallbackDataTransfer(): any {
  const data: Record<string, string> = {};
  return {
    get types() {
      return Object.keys(data);
    },
    getData(format: string) {
      return data[format.toLowerCase()] || '';
    },
    setData(format: string, value: string) {
      data[format.toLowerCase()] = String(value);
    },
    clearData(format?: string) {
      if (format) delete data[format.toLowerCase()];
      else for (const key of Object.keys(data)) delete data[key];
    },
    files: [],
    effectAllowed: 'all',
    dropEffect: 'none',
  };
}

// React installs a value tracker on the node, so a plain `el.value = x`
// updates the tracker's cached value and the subsequent `input` event looks
// like "no change"; controlled onChange handlers then never run (e.g. a
// password field keeps its submit button disabled). Call the prototype setter
// to bypass the tracker.
function setNativeProp(el: any, prop: 'value' | 'checked', value: any): void {
  let proto = Object.getPrototypeOf(el);
  while (proto) {
    const desc = Object.getOwnPropertyDescriptor(proto, prop);
    if (desc?.set) {
      desc.set.call(el, value);
      return;
    }
    proto = Object.getPrototypeOf(proto);
  }
  el[prop] = value;
}

function setValue(el: any, control: any): void {
  if (el.type === 'checkbox' || el.type === 'radio') {
    setNativeProp(el, 'checked', !!control.checked);
  } else if (el.isContentEditable) {
    el.textContent = control.value ?? '';
  } else if ('value' in el) {
    setNativeProp(el, 'value', control.value ?? '');
  } else {
    return;
  }
  el.dispatchEvent(new Event('input', { bubbles: true, composed: true }));
  el.dispatchEvent(new Event('change', { bubbles: true, composed: true }));
}

function dispatchKey(target: any, control: any): void {
  if (!target || typeof target.dispatchEvent !== 'function') return;
  const init: KeyboardEventInit = {
    key: control.key,
    code: control.code,
    keyCode: control.keyCode,
    which: control.keyCode,
    bubbles: true,
    cancelable: true,
    composed: true,
    ctrlKey: !!control.ctrlKey,
    shiftKey: !!control.shiftKey,
    altKey: !!control.altKey,
    metaKey: !!control.metaKey,
  } as KeyboardEventInit;
  const down = new KeyboardEvent('keydown', init);
  target.dispatchEvent(down);
  maybeSubmitOnEnter(target, control, down);
  target.dispatchEvent(new KeyboardEvent('keyup', init));
}

// Synthetic key events are untrusted, so the browser never performs its
// implicit "Enter submits the form" default action. Mimic it explicitly; a
// disabled submit button keeps the form blocked, like a real browser would.
function maybeSubmitOnEnter(target: any, control: any, down: KeyboardEvent): void {
  if (control.key !== 'Enter' || control.shiftKey || control.ctrlKey || control.altKey || control.metaKey) return;
  if (down.defaultPrevented) return;
  const el = target as HTMLElement;
  if (!el || typeof el.closest !== 'function' || el.isContentEditable) return;
  const tag = el.tagName;
  if (tag === 'TEXTAREA' || tag === 'BUTTON' || tag === 'A') return;
  const form = el.closest('form') as HTMLFormElement | null;
  if (!form || typeof form.requestSubmit !== 'function') return;
  const buttons = Array.from(
    form.querySelectorAll<HTMLButtonElement | HTMLInputElement>('button[type="submit"], input[type="submit"]'),
  );
  const submitter = buttons.find((button) => !button.disabled);
  if (buttons.length > 0 && !submitter) return;
  form.requestSubmit(submitter);
}

function scrollElement(el: any, control: any): void {
  const x = control.x || 0;
  const y = control.y || 0;
  if (el && typeof el.scrollTo === 'function') {
    el.scrollTo({ left: x, top: y });
  } else {
    window.scrollTo({ left: x, top: y });
  }
}
