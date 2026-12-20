/**
 * The operator's consent to store an agent's subscription usage (MAT-237).
 * One control, used wherever an operator signs an agent in and on the agent
 * page. Callers decide whether it applies (offersSubscriptionUsage).
 */
export function SubscriptionUsageCheckbox({
  checked,
  disabled,
  onChange,
}: {
  checked: boolean
  disabled?: boolean
  onChange: (enabled: boolean) => void
}) {
  return (
    <label className="flex items-start gap-2 text-sm text-text-primary">
      <input
        type="checkbox"
        className="mt-0.5"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
      />
      <span>
        Store subscription usage in Kyber
        <span className="mt-0.5 block text-xs text-text-muted">
          Stores the account email and usage percentages.
        </span>
      </span>
    </label>
  )
}
