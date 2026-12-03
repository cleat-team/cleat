---
section: upgrade
---
- **`--ambiguity-lookup` refused at boot a lookup operation whose request path this release would change (cleat#4515).** The lookup was sent with its operation unescaped; it now goes through the same URL builder as a call, which escapes it. A lookup operation that contains a character a URL path escapes (`/`, `?`, `#`, `%`, `;`, a space, and others) or that is exactly `.` or `..` stopped the worker at boot, naming the value. Before upgrading, check each lookup operation in `--ambiguity-lookup` and, where one is refused, rename the service-side route. A lookup operation made only of letters, digits and `._-:@~` is sent to the same path as before.
