// ui-component: ReviewBox (Vitest + RTL): reviews in arrival order with
// test IDs review-item-<repo lowercase>-<pr>, markdown rendered without
// raw HTML, trace links, and auto-scroll with "Jump to latest".
import { act, fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Review } from "../../src/api/types";
import { ReviewBox } from "../../src/components/ReviewBox/ReviewBox";
import { GRAFANA, healthOk } from "../fixtures";
import { phase1Snapshot, prReview, S_A, S_B } from "../prFixtures";
import { renderWithStore } from "./harness";

const opts = { snapshot: phase1Snapshot(), health: healthOk() };

/** jsdom has no layout: give the list a scroll geometry. */
function geometry(el: HTMLElement, g: { scrollHeight: number; clientHeight: number }) {
  Object.defineProperty(el, "scrollHeight", { configurable: true, get: () => g.scrollHeight });
  Object.defineProperty(el, "clientHeight", { configurable: true, get: () => g.clientHeight });
}

describe("ui-component: ReviewBox", () => {
  it("shows the empty state", () => {
    renderWithStore(<ReviewBox reviews={[]} />, opts);
    expect(screen.getByTestId("empty-reviews")).toHaveTextContent("Reviews appear here.");
  });

  it("lists the reviews oldest first with time, repo, PR, session, text and trace link", () => {
    renderWithStore(<ReviewBox reviews={[prReview(S_A, "A", 101), prReview(S_B, "B", 201), prReview(S_A, "A", 102)]} />, opts);
    const items = within(screen.getByTestId("review-list")).getAllByTestId(/^review-item-/);
    expect(items.map((i) => i.getAttribute("data-testid"))).toEqual([
      "review-item-a-101",
      "review-item-b-201",
      "review-item-a-102",
    ]);
    const first = items[0];
    expect(first).toHaveTextContent("repo A");
    expect(first).toHaveTextContent("PR #101");
    expect(within(first).getByTestId("review-session")).toHaveTextContent("2e3f4a5b");
    expect(within(first).getByTestId("review-text")).toHaveTextContent("Reviewed PR #101 in repo A.");
    expect(within(first).getByTestId("trace-link").getAttribute("href")).toContain(`${GRAFANA}/explore?left=`);
  });

  it("renders markdown like kagent's chat, and shows HTML as text", () => {
    const r: Review = {
      ...prReview(S_A, "A", 101),
      text: "**Reviewed.** Two findings:\n- retry loop\n- `ctx` ignored\n<script>alert(1)</script>",
    };
    renderWithStore(<ReviewBox reviews={[r]} />, opts);
    const text = screen.getByTestId("review-text");
    expect(text.querySelector("strong")).toHaveTextContent("Reviewed.");
    expect(text.querySelectorAll("li")).toHaveLength(2);
    expect(text.querySelector("code")).toHaveTextContent("ctx");
    expect(text.querySelector("script")).toBeNull();
    expect(text).toHaveTextContent("<script>alert(1)</script>");
  });

  it("follows the newest review, and offers 'Jump to latest' once the viewer scrolled up", () => {
    const g = { scrollHeight: 1000, clientHeight: 300 };
    const { rerender } = renderWithStore(<ReviewBox reviews={[prReview(S_A, "A", 101)]} />, opts);
    const list = screen.getByTestId("review-list");
    geometry(list, g);
    const wrap = (reviews: Review[]) => rerender(<ReviewBox reviews={reviews} />);
    // At the bottom: a new review scrolls to it.
    list.scrollTop = 700;
    fireEvent.scroll(list);
    g.scrollHeight = 1200;
    act(() => wrap([prReview(S_A, "A", 101), prReview(S_A, "A", 102)]));
    expect(list.scrollTop).toBe(1200);
    expect(screen.queryByTestId("review-jump-latest")).toBeNull();
    // Scrolled up: the box stays put and the chip appears.
    list.scrollTop = 100;
    fireEvent.scroll(list);
    g.scrollHeight = 1400;
    act(() => wrap([prReview(S_A, "A", 101), prReview(S_A, "A", 102), prReview(S_A, "A", 103)]));
    expect(list.scrollTop).toBe(100);
    fireEvent.click(screen.getByTestId("review-jump-latest"));
    expect(list.scrollTop).toBe(1400);
    expect(screen.queryByTestId("review-jump-latest")).toBeNull();
  });
});
