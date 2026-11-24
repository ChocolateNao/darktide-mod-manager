import { isBridgeErrorCode } from "@/types/errors";

/**
 * The bridge carries the Go error code, so this compares codes: a reworded
 * message must not decide whether the user gets a dialog.
 */
export function needsCredential(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "code" in error &&
    isBridgeErrorCode((error as { code: string }).code, "AUTH_REQUIRED")
  );
}
