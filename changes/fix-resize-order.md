Bug fixes:
- A process killed while a spool database grew (SIGKILL, the OOM
  killer) no longer makes the other processes that use it move the
  database aside at their next write, and space that a killed process
  had added to the file without reserving it can no longer end a
  process with SIGBUS on a full disk.
