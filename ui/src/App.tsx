// The app: theme, store, shell and routes. Routes are under basename /ui
// (main.tsx). Phase 0 (foundations) has only /ui/system; /ui/pr arrives in
// phase 1 (A2A) and /ui/incident in phase 3 (channels).
import { Navigate, Route, Routes } from "react-router-dom";
import { AppShell } from "./components/AppShell/AppShell";
import { SystemView } from "./components/SystemView/SystemView";
import type { LiveStore } from "./store/live";
import { StoreProvider } from "./store/store";
import { ThemeModeProvider } from "./theme/mode";

export function App({ store, kagentBase }: { store: LiveStore; kagentBase?: string }) {
  return (
    <ThemeModeProvider>
      <StoreProvider store={store}>
        <AppShell>
          <Routes>
            <Route path="/system" element={<SystemView kagentBase={kagentBase} />} />
            <Route path="*" element={<Navigate to="/system" replace />} />
          </Routes>
        </AppShell>
      </StoreProvider>
    </ThemeModeProvider>
  );
}
