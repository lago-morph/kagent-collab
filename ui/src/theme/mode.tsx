// Theme mode: dark by default, light for bright rooms, kept in local storage
// (ui-spec §2.1). Wraps the app in antd's ConfigProvider and Emotion's
// ThemeProvider with kagent's tokens (theme.ts).
import { Global, ThemeProvider } from "@emotion/react";
import { App as AntApp, ConfigProvider } from "antd";
import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";
import { antdThemeFor, themeFor, type ThemeMode } from "./theme";

export const THEME_STORAGE_KEY = "kagent-collab.theme";

export function readStoredMode(): ThemeMode {
  try {
    return window.localStorage.getItem(THEME_STORAGE_KEY) === "light" ? "light" : "dark";
  } catch {
    return "dark";
  }
}

const ModeContext = createContext<{ mode: ThemeMode; toggle(): void }>({
  mode: "dark",
  toggle: () => {},
});

export const useThemeMode = () => useContext(ModeContext);

export function ThemeModeProvider({ children, initial }: { children: ReactNode; initial?: ThemeMode }) {
  const [mode, setMode] = useState<ThemeMode>(() => initial ?? readStoredMode());
  const toggle = useCallback(() => {
    setMode((m) => {
      const next = m === "dark" ? "light" : "dark";
      try {
        window.localStorage.setItem(THEME_STORAGE_KEY, next);
      } catch {
        // local storage unavailable: the choice lasts for this page only
      }
      return next;
    });
  }, []);
  const ctx = useMemo(() => ({ mode, toggle }), [mode, toggle]);
  const theme = useMemo(() => themeFor(mode), [mode]);
  const antdTheme = useMemo(() => antdThemeFor(mode), [mode]);

  return (
    <ModeContext.Provider value={ctx}>
      <ConfigProvider theme={antdTheme}>
        <ThemeProvider theme={theme}>
          <Global
            styles={{
              "html, body": {
                margin: 0,
                background: theme.color.bg,
                color: theme.color.text,
                fontFamily: theme.font.body,
                colorScheme: mode,
              },
              "@media (prefers-reduced-motion: reduce)": {
                "*": { transition: "none !important", animation: "none !important" },
              },
            }}
          />
          <AntApp>{children}</AntApp>
        </ThemeProvider>
      </ConfigProvider>
    </ModeContext.Provider>
  );
}
