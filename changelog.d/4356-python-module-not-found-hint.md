---
section: changed
---
- **A Python workflow that fails at run time with `ModuleNotFoundError` now says why (cleat#4356).** A componentize-py component carries only the
  modules imported when it was built, so a module a workflow first imports inside a function body can be missing at run time, and the run's error
  named the module but not that cause. The failure keeps the guest's text verbatim and now appends a hint that the module was not imported when
  the component was built and should be imported at the top level of the workflow module. Any other exception's text is unchanged.
