// A quiet status pill in one of the theme's triples (kagent's tokens: Bg,
// Border, Text per status), as ui-spec §2.1 and §5 describe.
import { useTheme } from "@emotion/react";
import type { HTMLAttributes, ReactNode } from "react";

export type PillTone = "success" | "warning" | "danger" | "info" | "accent" | "muted";

export function Pill({
  tone,
  icon,
  children,
  ...rest
}: { tone: PillTone; icon?: ReactNode; children: ReactNode } & HTMLAttributes<HTMLSpanElement>) {
  const t = useTheme();
  const c =
    tone === "muted"
      ? { bg: "transparent", border: t.color.border, text: t.color.textMuted }
      : {
          bg: t.color[`${tone}Bg`],
          border: t.color[`${tone}Border`],
          text: t.color[`${tone}Text`],
        };
  return (
    <span
      {...rest}
      data-tone={tone}
      css={{
        display: "inline-flex",
        alignItems: "center",
        gap: t.space(1),
        padding: `0 ${t.space(2)}`,
        height: 22,
        borderRadius: 999,
        border: `1px solid ${c.border}`,
        background: c.bg,
        color: c.text,
        fontSize: 13,
        lineHeight: "20px",
        whiteSpace: "nowrap",
      }}
    >
      {icon}
      {children}
    </span>
  );
}
