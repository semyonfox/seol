# ADR-0002 Isolate published documents without breaking their assets

Published documents run under a CSP sandbox with an opaque origin. A
same-origin resource policy would block their own stylesheets, images and fonts.
Serve artifact assets with a cross-origin resource policy so those loads work.
The unguessable page URL still controls access to the files.

Apply CSP by default because browsers can run scripts in several document
formats. PDF, audio and video use built-in viewers that the sandbox would break,
so those media types are exempt. Inspect XML with an XML parser so the preflight
check sees namespaces and markup as the browser does.
