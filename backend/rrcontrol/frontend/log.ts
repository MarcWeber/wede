let enabled = false;

export function initLogging(value: boolean): void {
  enabled = value;
}

export function loggingEnabled(): boolean {
  return enabled;
}

export function debugLog(...args: any[]): void {
  if (enabled) console.log(...args);
}

export function debugWarn(...args: any[]): void {
  if (enabled) console.warn(...args);
}
