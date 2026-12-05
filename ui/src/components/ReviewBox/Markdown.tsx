// Markdown rendered like kagent's chat (kagent ui/src/components/conversation/
// MarkdownMessage.tsx): GitHub-flavoured markdown with single newlines kept
// as line breaks. No raw-HTML plugin, so HTML in model output is shown as
// text, and react-markdown's default URL transform drops unsafe schemes.
// The text itself is shown exactly as it arrived.
import { useTheme } from "@emotion/react";
import ReactMarkdown from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";

const REMARK_PLUGINS = [remarkGfm, remarkBreaks];

export function Markdown({ text, testId }: { text: string; testId?: string }) {
  const t = useTheme();
  return (
    <div
      data-testid={testId}
      css={{
        fontSize: 14,
        lineHeight: 1.5,
        overflowWrap: "anywhere",
        "& > :first-of-type": { marginTop: 0 },
        "& > :last-child": { marginBottom: 0 },
        "p, ul, ol, pre, table, blockquote": { margin: `${t.space(1)} 0` },
        "ul, ol": { paddingLeft: t.space(5) },
        code: { fontFamily: t.font.mono, fontSize: 13 },
        pre: {
          background: t.color.bg,
          border: `1px solid ${t.color.border}`,
          borderRadius: t.radius.sm,
          padding: t.space(2),
          overflowX: "auto",
        },
        a: { color: t.color.primaryText },
        "th, td": { border: `1px solid ${t.color.border}`, padding: `${t.space(1)} ${t.space(2)}` },
        table: { borderCollapse: "collapse" },
      }}
    >
      <ReactMarkdown
        remarkPlugins={REMARK_PLUGINS}
        components={{
          a: ({ node: _node, ...props }) => <a {...props} target="_blank" rel="noreferrer" />,
        }}
      >
        {text}
      </ReactMarkdown>
    </div>
  );
}
