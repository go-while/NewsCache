Bug fixes:
- With `History on`, a crossposted article whose body the spool holds only
  in a group the client may not read is served by message-ID again when the
  spool also has its overview record in a group the client may read. It was
  refused (502 or 480) when its Newsgroups header gives no read right, e.g.
  because of a control byte in it.
