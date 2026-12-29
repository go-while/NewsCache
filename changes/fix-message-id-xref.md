Bug fixes:
* An article fetched by Message-ID before a GROUP on that news server, or
  from another server than the current group's, lost the Xref entries of
  the groups that server is configured for. They stay now, as for an
  article fetched by number; other servers' entries are still removed.
