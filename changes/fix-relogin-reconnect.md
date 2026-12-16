Bug fixes:
- When the news server asks for the login again in the middle of a
  session and the connection breaks during that login, the command is
  sent again on the new, logged-in connection; NewsCache sent the
  login once more there, and a server that allows one login (502)
  made the command fail.
