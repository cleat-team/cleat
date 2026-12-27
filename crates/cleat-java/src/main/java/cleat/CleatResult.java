package cleat;

/**
 * A simple result type for cleat workflow operations.
 * Encapsulates a success value or an error message.
 * Inspired by Rust's {@code Result<T, E>} pattern, but simplified for
 * the cleat Java SDK.
 *
 * @param <T> the type of the success value
 */
public class CleatResult<T> {

    private final T value;
    private final String error;
    private final Integer errorCode;

    private CleatResult(T value, String error, Integer errorCode) {
        this.value = value;
        this.error = error;
        this.errorCode = errorCode;
    }

    /**
     * Create a success result wrapping the given value.
     *
     * @param value the success value
     * @param <T>   the type of the value
     * @return a new {@code CleatResult} representing success
     */
    public static <T> CleatResult<T> ok(T value) {
        return new CleatResult<>(value, null, null);
    }

    /**
     * Create an error result with the given error message.
     *
     * @param error the error description
     * @param <T>   the type parameter (inferred from context)
     * @return a new {@code CleatResult} representing failure
     */
    public static <T> CleatResult<T> err(String error) {
        return new CleatResult<>(null, error, null);
    }

    /**
     * Create an error result that carries the host's call-error code.
     * <p>
     * The code is the value the host packs into bits 8-39 of a failed host
     * call's result word (see {@code engine/callerrors.go}). Code 0 is a
     * meaningful value on a failure (a call cancelled before dispatch), which is
     * why {@link #getErrorCode()} returns an {@code Integer} rather than an
     * {@code int} with 0 meaning "none".
     *
     * @param error     the error description
     * @param errorCode the host's call-error code
     * @param <T>       the type parameter (inferred from context)
     * @return a new {@code CleatResult} representing failure
     */
    public static <T> CleatResult<T> err(String error, int errorCode) {
        return new CleatResult<>(null, error, errorCode);
    }

    /**
     * Re-wrap a failure as a result of another type, keeping its text and its
     * host call-error code. Package-private: SDK typed wrappers use it so a
     * parse step does not drop the code.
     */
    static <U> CleatResult<U> errFrom(CleatResult<?> r) {
        return new CleatResult<>(null, r.error, r.errorCode);
    }

    /**
     * Returns {@code true} if this result represents a success.
     */
    public boolean isOk() {
        return error == null;
    }

    /**
     * Returns {@code true} if this result represents an error.
     */
    public boolean isErr() {
        return error != null;
    }

    /**
     * Returns the success value, or {@code null} if this is an error result.
     */
    public T getValue() {
        return value;
    }

    /**
     * Returns the error message, or {@code null} if this is a success result.
     */
    public String getError() {
        return error;
    }

    /**
     * Returns the host's call-error code, or {@code null} on a success and on a
     * failure that carries no host code (a failure the SDK made itself, or a
     * host call whose result layout has no call-error code).
     */
    public Integer getErrorCode() {
        return errorCode;
    }

    /**
     * Returns {@code true} when the failure carries a host call-error code the
     * engine marks retryable: code 1 (timeout) or code 2 (unavailable,
     * which includes a wait that timed out). Mirrors
     * {@code engine/callerrors.go} (the retryable set) and Go's
     * {@code cleat/runtime.go}. {@code false} on a success and on a failure with
     * no code.
     */
    public boolean isRetryable() {
        return errorCode != null && (errorCode == 1 || errorCode == 2);
    }

    /**
     * Returns the success value, or {@code null} if this is an error result.
     * Alias for {@link #getValue()}.
     */
    public T valueOrNull() {
        return value;
    }

    /**
     * Returns the error message, or {@code null} if this is a success result.
     * Alias for {@link #getError()}.
     */
    public String errorOrNull() {
        return error;
    }

    /**
     * Unwraps the value as a string, returning a default if this is an error
     * or the value is null.
     *
     * @param defaultValue the fallback string
     * @return the string representation of the value, or the default
     */
    public String unwrapOrElse(String defaultValue) {
        if (isOk() && value != null) {
            return value.toString();
        }
        return defaultValue;
    }

    @Override
    public String toString() {
        if (isOk()) {
            return "Ok(" + (value != null ? value : "null") + ")";
        }
        return "Err(" + error + ")";
    }

    @Override
    public boolean equals(Object o) {
        if (this == o) return true;
        if (!(o instanceof CleatResult)) return false;
        CleatResult<?> that = (CleatResult<?>) o;
        if (isOk() != that.isOk()) return false;
        if (isOk()) {
            return value != null ? value.equals(that.value) : that.value == null;
        }
        if (error != null ? !error.equals(that.error) : that.error != null) return false;
        return errorCode != null ? errorCode.equals(that.errorCode) : that.errorCode == null;
    }

    @Override
    public int hashCode() {
        if (isOk()) {
            return value != null ? value.hashCode() : 0;
        }
        return 31 * (31 + (error != null ? error.hashCode() : 0)) + (errorCode != null ? errorCode.hashCode() : 0);
    }
}
