import { RESIZE_FIELDS, type ResizeForm } from '../lib/podResize'
import { Field, TextInput } from './primitives'

/** A container's CPU and memory, as the four quantities a manifest holds. */
export function ContainerResourceFields({
  value,
  errors,
  onChange,
}: {
  value: ResizeForm
  errors: Partial<ResizeForm>
  onChange: (next: ResizeForm) => void
}) {
  return (
    <div className="grid gap-4 sm:grid-cols-2">
      {RESIZE_FIELDS.map(({ field, label }) => (
        <Field key={field} label={label} htmlFor={`resize-${field}`} error={errors[field]}>
          <TextInput
            id={`resize-${field}`}
            value={value[field]}
            placeholder="Not set"
            autoComplete="off"
            spellCheck={false}
            onChange={(event) => onChange({ ...value, [field]: event.target.value })}
          />
        </Field>
      ))}
    </div>
  )
}
