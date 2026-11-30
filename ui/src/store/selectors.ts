// Selectors over the store. Each returns a slice by reference or a primitive,
// so useSyncExternalStore sees a stable value between unrelated events.
import type { CheckResult, Health } from "../api/types";
import { FOOTER_CHECKS, type FooterItem } from "../api/links";
import type { State } from "./reducer";

export const selectView = (s: State) => s.view;
export const selectLoaded = (s: State) => s.view !== null;
export const selectPhase = (s: State) => s.view?.phase ?? null;
export const selectPolicy = (s: State) => s.view?.policy ?? null;
export const selectBuild = (s: State) => s.view?.build ?? null;
export const selectCatalog = (s: State) => s.view?.catalog ?? null;
export const selectSessions = (s: State) => s.view?.sessions ?? null;
export const selectRecentTraces = (s: State) => s.view?.recentTraces ?? null;
export const selectConnection = (s: State) => s.connection;
export const selectLastContactAt = (s: State) => s.lastContactAt;
export const selectHealth = (s: State) => s.health;
export const selectGrafanaBaseUrl = (s: State) => s.health?.grafanaBaseUrl ?? "";

/** A footer item's state: ok when all its checks are ok; unknown before the first poll. */
export function footerItemState(
  health: Health | null,
  item: FooterItem,
): { ok: boolean | null; detail: string } {
  if (!health) return { ok: null, detail: "" };
  const results: (CheckResult | undefined)[] = FOOTER_CHECKS[item].map((c) => health.checks[c]);
  const ok = results.every((r) => r?.ok === true);
  const detail = results
    .filter((r): r is CheckResult => !!r && !r.ok && !!r.detail)
    .map((r) => r.detail)
    .join("; ");
  return { ok, detail };
}

/** Telemetry is delayed when the collector or otel-lgtm is not ok (ui-spec §7). */
export function telemetryDelayed(health: Health | null): boolean {
  return footerItemState(health, "telemetry").ok === false;
}

/** Primitives that exist from a phase on (glossary phases, ui-spec §6). */
export const PRIMITIVE_FROM_PHASE = { a2a: 1, kv: 2, channel: 3, object: 5 } as const;
