import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type * as BridgeClient from "@/bridge/client";
import { useModsQuery } from "@/hooks/queries";
import { useConfigStore } from "@/stores/config.store";
import type { AppConfig } from "@/types/domain";

vi.mock("@/bridge/client", async (importOriginal) => ({
  ...(await importOriginal<typeof BridgeClient>()),
  checkModUpdates: vi.fn(),
  detectConflicts: vi.fn(),
  listMods: vi.fn(),
  loadOrder: vi.fn(),
  setConfigValue: vi.fn(),
  symlinkStatus: vi.fn(),
}));

const api = await import("@/bridge/client");

function makeClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  });
}

function wrapperFor(client: QueryClient) {
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

function setAutoUpdate(
  enabled: boolean,
  checkIntervalHours?: number,
  lastCheck?: string
): void {
  useConfigStore.setState({
    config: {
      autoUpdate: { enabled, checkIntervalHours, lastCheck },
    } as AppConfig,
  });
}

describe("useModsQuery update checks", () => {
  beforeEach(() => {
    useConfigStore.setState({ config: null });
    vi.mocked(api.checkModUpdates).mockReset().mockResolvedValue([]);
    vi.mocked(api.detectConflicts).mockReset().mockResolvedValue([]);
    vi.mocked(api.listMods).mockReset().mockResolvedValue([]);
    vi.mocked(api.loadOrder).mockReset().mockResolvedValue([]);
    vi.mocked(api.setConfigValue).mockReset().mockResolvedValue(null);
    vi.mocked(api.symlinkStatus).mockReset().mockResolvedValue([]);
  });

  it("skips the source check while automatic updates are off", async () => {
    setAutoUpdate(false);

    renderHook(() => useModsQuery(true), { wrapper: wrapperFor(makeClient()) });

    await waitFor(() => expect(api.listMods).toHaveBeenCalled());
    expect(api.checkModUpdates).not.toHaveBeenCalled();
  });

  it("waits out the configured interval from the last check", async () => {
    setAutoUpdate(true, 6, new Date(Date.now() - 3_600_000).toISOString());

    renderHook(() => useModsQuery(true), { wrapper: wrapperFor(makeClient()) });

    await waitFor(() => expect(api.listMods).toHaveBeenCalled());
    expect(api.checkModUpdates).not.toHaveBeenCalled();
  });

  it("checks once the configured interval has passed", async () => {
    setAutoUpdate(true, 6, new Date(Date.now() - 7 * 3_600_000).toISOString());

    renderHook(() => useModsQuery(true), { wrapper: wrapperFor(makeClient()) });

    await waitFor(() => expect(api.checkModUpdates).toHaveBeenCalled());
    expect(api.setConfigValue).toHaveBeenCalledWith(
      "auto_update.last_check",
      expect.any(String)
    );
  });

  it("starts checking when the setting is turned on later", async () => {
    setAutoUpdate(false);

    renderHook(() => useModsQuery(true), { wrapper: wrapperFor(makeClient()) });

    await waitFor(() => expect(api.listMods).toHaveBeenCalled());
    expect(api.checkModUpdates).not.toHaveBeenCalled();

    act(() => setAutoUpdate(true, 6));

    await waitFor(() => expect(api.checkModUpdates).toHaveBeenCalled());
  });
});
