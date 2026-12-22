import type { z } from "zod";

import type { configWireSchema } from "@/lib/schemas/config";
import { hookPhases } from "@/lib/schemas/mod";
import type {
  AppConfig,
  HookPhase,
  HookScript,
  ModHooks,
  ScriptPermissions,
  SearchQuery,
} from "@/types/domain";

type WireHookScript = {
  language: string;
  content: string;
  working_dir?: string;
  env: string[];
  timeout?: number;
  name?: string;
  disabled?: boolean;
};

/**
 * Request-direction mappers. Posting camelCase where Go reads snake_case would
 * silently lose fields.
 */
const toWireHookScript = (script: HookScript): WireHookScript => ({
  language: script.language,
  content: script.content,
  working_dir: script.workingDir,
  env: script.env ?? [],
  timeout: script.timeout,
  name: script.name,
  disabled: script.disabled ?? false,
});

export const toWireHooks = (
  hooks: ModHooks
): Record<HookPhase, WireHookScript[]> =>
  Object.fromEntries(
    hookPhases.map((phase: HookPhase) => [
      phase,
      (hooks[phase] ?? []).map(toWireHookScript),
    ])
  ) as Record<HookPhase, WireHookScript[]>;

export const toWireSearchQuery = (query: SearchQuery) => ({
  query: query.query,
  game_version: query.gameVersion,
  sort_by: query.sortBy,
  tags: query.tags ?? [],
  page: query.page,
  page_size: query.pageSize,
});

/**
 * `SetConfigValue` takes every setting as a string and interprets it per key —
 * `strconv.ParseBool` for booleans, `strconv.Atoi` for numbers — so formatting
 * lives here.
 */
export const toConfigValue = (value: unknown): string => {
  if (typeof value === "boolean") return value ? "true" : "false";
  if (Array.isArray(value)) return value.join(",");
  if (value === undefined || value === null) return "";
  return String(value);
};

type ConfigWire = z.infer<typeof configWireSchema>;
type PermissionsWire = ConfigWire["hooks"]["permissions"]["default"];

const toWirePermissions = (p: ScriptPermissions): PermissionsWire => ({
  fs_read: p.fsRead,
  fs_write: p.fsWrite,
  config_read: p.configRead,
  config_write: p.configWrite,
  storage_read: p.storageRead,
  env_read: p.envRead,
  timeout_seconds: p.timeoutSeconds ?? null,
});

/**
 * Whole-config request mapper: `UpdateConfig` posts one object, so the camelCase
 * AppConfig must become the snake_case the Go struct's JSON tags read.
 */
export const toWireConfig = (config: AppConfig): ConfigWire => ({
  hooks: {
    permissions: {
      default: toWirePermissions(config.hooks.permissions.default),
      games: Object.fromEntries(
        Object.entries(config.hooks.permissions.games).map(([id, value]) => [
          id,
          toWirePermissions(value),
        ])
      ),
      mods: Object.fromEntries(
        Object.entries(config.hooks.permissions.mods).map(([id, value]) => [
          id,
          toWirePermissions(value),
        ])
      ),
    },
    default_timeout: config.hooks.defaultTimeout,
    max_timeout: config.hooks.maxTimeout,
  },
  sources: Object.fromEntries(
    Object.entries(config.sources).map(([id, source]) => [
      id,
      {
        options: source.options ?? null,
        api_key: source.apiKey ?? undefined,
        paths: source.paths ?? [],
        enabled: source.enabled,
      },
    ])
  ),
  games: Object.fromEntries(
    Object.entries(config.games).map(([id, game]) => [
      id,
      {
        path: game.path ?? undefined,
        source: game.source ?? undefined,
        mods_folder_override: game.modsFolderOverride ?? undefined,
        install_method: game.installMethod ?? undefined,
        icon: game.icon ?? undefined,
        auto_detect: game.autoDetect,
      },
    ])
  ),
  active_game: config.activeGame,
  ui: {
    theme: config.ui.theme,
    language: config.ui.language,
    compact_mode: config.ui.compactMode,
  },
  advanced: { enable_experimental: config.advanced.enableExperimental },
  storage: {
    path: config.storage.path,
    backup_retention_days: config.storage.backupRetentionDays,
  },
  auto_update: {
    notify_on_update: config.autoUpdate.notifyOnUpdate ?? null,
    last_check: config.autoUpdate.lastCheck ?? undefined,
    enabled: config.autoUpdate.enabled,
    check_interval_hours: config.autoUpdate.checkIntervalHours,
    download_automatically: config.autoUpdate.downloadAutomatically,
  },
  cache: {
    path: config.cache.path,
    max_size_gb: config.cache.maxSizeGb,
    max_age_days: config.cache.maxAgeDays,
    verify_hashes: config.cache.verifyHashes,
  },
  sharing: {
    p2p: {
      stun_servers: config.sharing.p2p.stunServers ?? [],
      turn_relays: config.sharing.p2p.turnRelays ?? [],
      expiry_days: config.sharing.p2p.expiryDays,
      chunk_size_kb: config.sharing.p2p.chunkSizeKb ?? null,
      gather_timeout_seconds: config.sharing.p2p.gatherTimeoutSeconds ?? null,
      disable_multicast_dns: config.sharing.p2p.disableMulticastDns,
      disable_default_stun: config.sharing.p2p.disableDefaultStun,
    },
  },
  logging: {
    level: config.logging.level,
    directory: config.logging.directory ?? undefined,
    redact: config.logging.redact ?? [],
    max_size_mb: config.logging.maxSizeMb,
    max_backups: config.logging.maxBackups,
    max_age_days: config.logging.maxAgeDays,
    compress: config.logging.compress,
  },
  security: { allow_action_commands: config.security.allowActionCommands },
});
