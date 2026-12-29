import { Card } from './Card'
import { usePendingQuestion } from '../hooks/usePendingQuestion'

// PendingQuestionCard shows the question the agent's harness is asking its
// operator (MAT-259), read-only. It renders nothing unless a question is
// pending. The stream is open only while `enabled` and the tab is visible.
export function PendingQuestionCard({ agentName, enabled }: { agentName: string; enabled: boolean }) {
  const state = usePendingQuestion(agentName, enabled)
  if (state.status !== 'pending') return null
  return (
    <Card className="min-w-0 [overflow-wrap:anywhere]">
      <h2 className="text-sm font-semibold text-text-primary">{agentName} is asking</h2>
      <div className="mt-3 space-y-4 divide-y divide-border-subtle [&>*+*]:pt-4">
        {state.question.questions.map((q, i) => (
          <div key={i}>
            {q.header && <p className="mb-1 text-xs font-medium text-text-secondary">{q.header}</p>}
            <p className="whitespace-pre-wrap text-sm leading-relaxed text-text-primary">{q.text}</p>
            {q.options.length > 0 && (
              <ul className="mt-3 list-disc space-y-2 pl-5 marker:text-text-muted">
                {q.options.map((o, j) => (
                  <li key={j} className="text-sm leading-snug text-text-primary">
                    <span className="font-medium">{o.label}</span>
                    {o.description && <span className="mt-0.5 block text-xs leading-normal text-text-secondary">{o.description}</span>}
                  </li>
                ))}
              </ul>
            )}
          </div>
        ))}
      </div>
    </Card>
  )
}
