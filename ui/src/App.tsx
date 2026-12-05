// The app: theme, store, shell and routes. Routes are under basename /ui
// (main.tsx). /ui/system is there from phase 0 (foundations), /ui/pr from
// phase 1 (A2A); /ui/incident arrives in phase 3 (channels). A tab the
// running phase does not support is hidden, and its route goes to System.
import type { ReactElement } from "react";
import { Navigate, Route, Routes } from "react-router-dom";
import { AppShell } from "./components/AppShell/AppShell";
import { PrView } from "./components/PrView/PrView";
import { SystemView } from "./components/SystemView/SystemView";
import type { LiveStore } from "./store/live";
import { selectPhase } from "./store/selectors";
import { StoreProvider, useStore } from "./store/store";
import { ThemeModeProvider } from "./theme/mode";

/** The first phase each scenario tab shows in (ui-spec §6). */
export const PR_VIEW_FROM_PHASE = 1;

export function App({ store, kagentBase }: { store: LiveStore; kagentBase?: string }) {
  return (
    <ThemeModeProvider>
      <StoreProvider store={store}>
        <AppShell>
          <Routes>
            <Route path="/system" element={<SystemView kagentBase={kagentBase} />} />
            <Route path="/pr" element={<PhaseGate from={PR_VIEW_FROM_PHASE} element={<PrView kagentBase={kagentBase} />} />} />
            <Route path="*" element={<Home />} />
          </Routes>
        </AppShell>
      </StoreProvider>
    </ThemeModeProvider>
  );
}

/** Shows the view from its phase on; before the snapshot it renders the view's own skeleton. */
function PhaseGate({ from, element }: { from: number; element: ReactElement }) {
  const phase = useStore(selectPhase);
  if (phase !== null && phase < from) return <Navigate to="/system" replace />;
  return element;
}

/** `/ui/` opens the PR review view from phase 1 (A2A), the System view before. */
function Home() {
  const phase = useStore(selectPhase);
  if (phase === null) return null;
  return <Navigate to={phase >= PR_VIEW_FROM_PHASE ? "/pr" : "/system"} replace />;
}
