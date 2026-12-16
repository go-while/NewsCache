Bug fixes:
- On a full disk, a cached group whose first or last article number
  changed on the news server is read as before (the spool keeps its
  old index); every command on it answered 403 until there was space
  again.
