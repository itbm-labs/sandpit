// <SecretField> is the password field of a secret value or a login code.
// The value stays in the input element only: no React state, no store and
// no log gets it. take() reads the value and clears the field at once, so
// the value is gone from the page before the call to the Go side starts.
// The screen keeps only a flag that tells if the field has text.

import { type RefObject, useCallback, useRef, useState } from "react";

export interface SecretFieldState {
  /** ref goes to the input element. */
  ref: RefObject<HTMLInputElement | null>;
  /** filled tells that the field has text. */
  filled: boolean;
  /** onInput updates filled. Give it to the input element. */
  onInput: () => void;
  /** take returns the value and clears the field. */
  take: () => string;
  /** clear clears the field. */
  clear: () => void;
}

/** useSecretField returns the state of a secret field. */
export function useSecretField(): SecretFieldState {
  const ref = useRef<HTMLInputElement | null>(null);
  const [filled, setFilled] = useState(false);
  const onInput = useCallback(() => {
    setFilled((ref.current?.value ?? "") !== "");
  }, []);
  const clear = useCallback(() => {
    if (ref.current) {
      ref.current.value = "";
    }
    setFilled(false);
  }, []);
  const take = useCallback(() => {
    const v = ref.current?.value ?? "";
    clear();
    return v;
  }, [clear]);
  return { ref, filled, onInput, take, clear };
}

export interface SecretFieldProps {
  id: string;
  field: SecretFieldState;
  /** reveal shows the text, for a login code that is not a secret value. */
  reveal?: boolean;
  placeholder?: string;
  autoFocus?: boolean;
  testId?: string;
  /** describedBy is the ID of the help text. */
  describedBy?: string;
}

export function SecretField({ id, field, reveal, placeholder, autoFocus, testId, describedBy }: SecretFieldProps) {
  return (
    <input
      id={id}
      ref={field.ref}
      className="input mono"
      type={reveal ? "text" : "password"}
      onInput={field.onInput}
      placeholder={placeholder}
      autoComplete="off"
      autoCorrect="off"
      autoCapitalize="off"
      spellCheck={false}
      data-autofocus={autoFocus ? true : undefined}
      data-testid={testId}
      aria-describedby={describedBy}
    />
  );
}
