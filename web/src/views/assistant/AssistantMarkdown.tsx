import React, { useState } from 'react';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { Check, Copy, ExternalLink } from 'lucide-react';

interface AssistantMarkdownProps {
  content: string;
  onClickJobId?: (jobId: string) => void;
  onClickTrialId?: (trialId: string) => void;
}

const JOB_ID_RE = /^job_[a-zA-Z0-9_-]{4,64}$/;
const TRIAL_ID_RE = /^tr_[a-zA-Z0-9_-]{4,64}$/;

const CodeBlockWithCopy: React.FC<{ children: React.ReactNode; className?: string }> = ({
  children,
  className,
}) => {
  const [copied, setCopied] = useState(false);
  const raw = String(children ?? '').replace(/\n$/, '');
  const lang = className?.replace(/^language-/, '') ?? '';

  return (
    <div className="my-2.5 rounded-lg border border-[var(--pb-border-strong)] overflow-hidden bg-[var(--pb-code-bg)]">
      <div className="px-3 py-1 border-b border-[var(--pb-border)] bg-slate-900/60 flex items-center justify-between text-[11px] font-mono text-slate-400">
        <span>{lang || 'text'}</span>
        <button
          type="button"
          onClick={() => {
            navigator.clipboard?.writeText(raw).catch(() => {});
            setCopied(true);
            window.setTimeout(() => setCopied(false), 1500);
          }}
          className="inline-flex items-center gap-1 hover:text-white cursor-pointer"
        >
          {copied ? <Check className="w-3 h-3 text-emerald-400" /> : <Copy className="w-3 h-3" />}
          <span>{copied ? 'Copied' : 'Copy'}</span>
        </button>
      </div>
      <pre className="p-3 overflow-x-auto text-[12px] leading-relaxed font-mono text-[var(--pb-code-text)]">
        <code>{raw}</code>
      </pre>
    </div>
  );
};

export const AssistantMarkdown: React.FC<AssistantMarkdownProps> = ({
  content,
  onClickJobId,
  onClickTrialId,
}) => {
  return (
    <div className="text-[13.5px] leading-relaxed text-[var(--pb-text)] space-y-2 break-words">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        components={{
          h1: ({ children }) => (
            <h1 className="text-[16px] font-bold mt-3 mb-1.5 text-[var(--pb-text)]">{children}</h1>
          ),
          h2: ({ children }) => (
            <h2 className="text-[14.5px] font-bold mt-3 mb-1 text-[var(--pb-text)]">{children}</h2>
          ),
          h3: ({ children }) => (
            <h3 className="text-[13.5px] font-bold mt-2.5 mb-1 text-[var(--pb-text)]">
              {children}
            </h3>
          ),
          p: ({ children }) => <p className="leading-relaxed">{children}</p>,
          ul: ({ children }) => <ul className="list-disc pl-5 space-y-1">{children}</ul>,
          ol: ({ children }) => <ol className="list-decimal pl-5 space-y-1">{children}</ol>,
          li: ({ children }) => <li className="leading-relaxed">{children}</li>,
          blockquote: ({ children }) => (
            <blockquote className="border-l-2 border-blue-500 pl-3 py-0.5 text-[var(--pb-text-secondary)] bg-[var(--pb-surface-2)]/60 rounded-r">
              {children}
            </blockquote>
          ),
          table: ({ children }) => (
            <div className="my-2.5 overflow-x-auto rounded-lg border border-[var(--pb-border)]">
              <table className="w-full text-left border-collapse text-[12.5px]">{children}</table>
            </div>
          ),
          thead: ({ children }) => (
            <thead className="bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] font-semibold">
              {children}
            </thead>
          ),
          th: ({ children }) => (
            <th className="py-2 px-3 border-b border-[var(--pb-border)] whitespace-nowrap">
              {children}
            </th>
          ),
          td: ({ children }) => (
            <td className="py-1.5 px-3 border-b border-[var(--pb-border)] align-top">{children}</td>
          ),
          pre: ({ children }) => <>{children}</>,
          code: ({ className, children }) => {
            const text = String(children ?? '').trim();
            const isBlock = Boolean(className) || String(children ?? '').includes('\n');
            if (isBlock) {
              return <CodeBlockWithCopy className={className}>{children}</CodeBlockWithCopy>;
            }
            if (JOB_ID_RE.test(text) && onClickJobId) {
              return (
                <button
                  type="button"
                  onClick={() => onClickJobId(text)}
                  className="inline-flex items-center gap-1 px-1.5 py-0.5 mx-0.5 rounded font-mono text-[12px] font-semibold bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800 hover:border-blue-500 cursor-pointer align-baseline"
                >
                  <span>{text}</span>
                  <ExternalLink className="w-2.5 h-2.5 opacity-75" />
                </button>
              );
            }
            if (TRIAL_ID_RE.test(text) && onClickTrialId) {
              return (
                <button
                  type="button"
                  onClick={() => onClickTrialId(text)}
                  className="inline-flex items-center gap-1 px-1.5 py-0.5 mx-0.5 rounded font-mono text-[12px] font-semibold bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800 hover:border-indigo-500 cursor-pointer align-baseline"
                >
                  <span>{text}</span>
                  <ExternalLink className="w-2.5 h-2.5 opacity-75" />
                </button>
              );
            }
            return (
              <code className="px-1.5 py-0.5 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)] font-mono text-[12px] text-[var(--pb-text)]">
                {children}
              </code>
            );
          },
        }}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
};
