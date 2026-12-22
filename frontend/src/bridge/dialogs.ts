/**
 * The layer above the raw bridge calls: the desktop gestures the UI needs and
 * the Wails runtime owns — clipboard, window chrome, file drop — plus the policy
 * that turns a cancel into "leave the field alone" and a reset into "use the
 * platform default".
 */

import { Browser, Clipboard, Events } from "@wailsio/runtime";

import { chooseDirectory, chooseFile, revealDirectory } from "@/bridge/client";
import { BridgeError } from "@/types/errors";

/**
 * Sentinel meaning "the user wants the platform default". It mirrors
 * `commands.DefaultPathRequest` in `internal/commands/path.go`; that Go const is
 * unexported, so the value is written down in both places. A NUL cannot occur in
 * a path, which makes it safe as a request no real directory could ever mean.
 */
export const DEFAULT_PATH_REQUEST = "\u0000";

export type DirectoryChoice =
  | { kind: "chosen"; path: string }
  | { kind: "cleared" }
  | { kind: "cancelled" };

/**
 * Whether the Wails runtime is reachable at all.
 *
 * Wails injects `window._wails.environment` only into its own webview. The
 * runtime module itself creates `window._wails` in a browser dev server too,
 * so the environment object is the marker that actually distinguishes them.
 */
export function hasWailsRuntime(): boolean {
  if (typeof window === "undefined") return false;
  const environment = (window as { _wails?: { environment?: unknown } })._wails
    ?.environment;
  return typeof environment === "object" && environment !== null;
}

/**
 * A folder field with three outcomes. Cancelling must leave the form untouched,
 * and "reset to the platform default" must be expressible even though `""`
 * already means the default in every `domain.Config` path field.
 */
export async function pickDirectory(start: string): Promise<DirectoryChoice> {
  const [path, cleared] = await chooseDirectory(start);
  if (cleared) return { kind: "cleared" };
  if (path === "") return { kind: "cancelled" };
  return { kind: "chosen", path };
}

export async function pickFile(
  start: string,
  patterns: string[] = []
): Promise<string | null> {
  const path = await chooseFile(start, patterns);
  return path === "" ? null : path;
}

/** Shows a folder in the file manager — a different job from choosing one. */
export const revealPath = revealDirectory;

/** Hands a link to the browser, with a tab fallback for a plain browser dev server. */
export function openLink(url: string): void {
  if (hasWailsRuntime()) {
    void Browser.OpenURL(url);
    return;
  }

  window.open(url, "_blank", "noopener,noreferrer");
}

/** Copies text and reports whether the OS accepted it, so a UI can show a hint. */
export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await Clipboard.SetText(text);
    return true;
  } catch {
    return false;
  }
}

/** Reads the clipboard; an unavailable clipboard yields an empty string. */
export async function pasteFromClipboard(): Promise<string> {
  try {
    return (await Clipboard.Text()) ?? "";
  } catch {
    return "";
  }
}

/* DOM focus events stand in for the native window state so a silent Linux
   webview still reports whether the user is looking at it. */
let windowFocused = true;
const focusListeners = new Set<(focused: boolean) => void>();
let focusWired = false;

function ensureFocusWiring(): void {
  if (focusWired || typeof window === "undefined") return;
  focusWired = true;
  windowFocused = document.hasFocus();
  window.addEventListener("focus", () => setWindowFocused(true));
  window.addEventListener("blur", () => setWindowFocused(false));
}

function setWindowFocused(focused: boolean): void {
  if (windowFocused === focused) return;
  windowFocused = focused;
  for (const listener of focusListeners) listener(focused);
}

export function isWindowFocused(): boolean {
  ensureFocusWiring();
  return windowFocused;
}

export function onWindowFocusChange(
  listener: (focused: boolean) => void
): () => void {
  ensureFocusWiring();
  focusListeners.add(listener);
  return () => focusListeners.delete(listener);
}

/* Wails v3 no longer exposes native dark/light titlebar switching; the webview
   follows the system appearance and the app's CSS theme handles the content. */
export function applyWindowTheme(dark: boolean): void {
  void dark;
}

export interface DroppedPaths {
  x: number;
  y: number;
  paths: string[];
}

/** Event emitted by main.go when the native window receives dropped files. */
export const FILES_DROPPED_EVENT = "wails:files-dropped";

/**
 * Window-level file drop, so the overlay appears wherever the user happens to
 * be. The backend delivers the resolved paths; v3 only sends them for elements
 * marked with `data-file-drop-target`.
 */
export function onFileDrop(handler: (drop: DroppedPaths) => void): () => void {
  // No runtime means no drops; the caller still gets the unsubscribe shape it
  // expects, so a mount effect does not need to know which window it is in.
  if (!hasWailsRuntime()) return () => undefined;
  return Events.On(FILES_DROPPED_EVENT, (event) => {
    const data = event.data as
      { x?: unknown; y?: unknown; paths?: unknown } | undefined;
    if (!Array.isArray(data?.paths) || data.paths.length === 0) return;
    handler({
      x: Number(data.x) || 0,
      y: Number(data.y) || 0,
      paths: data.paths.filter(
        (path): path is string => typeof path === "string"
      ),
    });
  });
}

/* Asked once and cached: browser dev has no runtime and therefore no drops. */
let resolvablePaths: boolean | null = null;

export function canResolveDroppedPaths(): boolean {
  if (resolvablePaths === null) {
    resolvablePaths = hasWailsRuntime();
  }
  return resolvablePaths;
}

export function describeBridgeFailure(error: unknown): string {
  if (error instanceof BridgeError) return error.message;
  if (error instanceof Error) return error.message;
  return String(error);
}
