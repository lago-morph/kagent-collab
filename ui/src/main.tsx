import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";
import { App } from "./App";
import { LiveStore } from "./store/live";

const store = new LiveStore();
store.start();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter basename="/ui">
      <App store={store} />
    </BrowserRouter>
  </StrictMode>,
);
