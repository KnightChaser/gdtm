import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { App } from "./App";

describe("App", () => {
  it("renders the bootstrap shell title", () => {
    render(<App />);
    expect(
      screen.getByRole("heading", { name: /gdtm — Google Drive Transfer Manager/i })
    ).toBeTruthy();
    expect(screen.getByText("Bootstrap")).toBeTruthy();
  });
});
