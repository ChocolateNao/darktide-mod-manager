/**
 * Renders seconds in Go's syntax, which `domain.Duration` parses and a
 * hand-edited config file contains.
 */
export function goDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return "0s";

  let rest = Math.floor(seconds);
  let out = "";

  const hours = Math.floor(rest / 3600);
  if (hours > 0) {
    out += `${hours}h`;
    rest -= hours * 3600;
  }

  const minutes = Math.floor(rest / 60);
  if (minutes > 0) {
    out += `${minutes}m`;
    rest -= minutes * 60;
  }

  // Seconds are appended so 3661 stays "1h1m1s": rounding to "1h1m" would
  // shorten a timeout by a second every time the form was saved.
  if (rest > 0) out += `${rest}s`;

  return out || "0s";
}
