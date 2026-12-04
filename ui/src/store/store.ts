// React access to the one store, through useSyncExternalStore. A selector
// returns a slice; the reducer keeps untouched slices by reference, so a
// component re-renders only when its slice changes.
import { createContext, createElement, useContext, useSyncExternalStore, type ReactNode } from "react";
import type { LiveStore } from "./live";
import type { State } from "./reducer";

const StoreContext = createContext<LiveStore | null>(null);

export function StoreProvider({ store, children }: { store: LiveStore; children: ReactNode }) {
  return createElement(StoreContext.Provider, { value: store }, children);
}

export function useStore<T>(selector: (s: State) => T): T {
  const store = useContext(StoreContext);
  if (!store) throw new Error("useStore outside StoreProvider");
  return useSyncExternalStore(store.subscribe, () => selector(store.getState()));
}
