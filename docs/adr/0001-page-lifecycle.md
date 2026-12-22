# ADR-0001 Keep the page row and content in step

SQLite records whether a page is active, expired, or deleted. Inserts begin
active, active pages can expire or be deleted, and expired pages can be deleted.
Dead pages never become active again. Only dead pages can have their files
removed, and the removal flag is final. Content versions never go backwards
because cleanup removes version directories the row no longer references.

The server holds a process-local mutex across changes to the row and its page
directory. Replacement moves a staged tree into place before making the row
point to it. A crash between those steps leaves an unused version directory.
The next replacement can clear its target, and the sweep removes unreferenced
versions after a grace period. A database constraint cannot undo a disk delete,
so file reclamation checks the row under the same lock before removing content.
A failed removal leaves the flag unset for the next sweep.

The grace period also gives another process time to finish placing files.
It does not coordinate writes between replicas.

Page reads cache the row. A write clears the entry only after it commits, so a
read that started earlier could store the old row afterwards. Every cache fill
notes how many clears have happened and stores nothing if that number moved
while it was reading.
