---
section: fixed
---
- **`engine.WithPluginCallObserver`'s observer is called (cleat#5167).** The option's doc comment promised an observer "called after every plugin
  function invocation" and the engine called it after none, so an embedder that set one measured nothing. It now fires on both plugin call paths, after
  the function has run: on a unary call with the function's own duration and error, and on a streaming call once the stream has finished draining -- so a
  streaming call's duration includes the drain, can outlast the function on a cancelled stream whose producer is slow to close, and is not
  reported at all on a stream that never closes. It
  does not fire where no function ran -- a replay serving a recorded answer, or a call refused before the function was reached. No shipped binary sets
  the option, and its public shape is unchanged.
