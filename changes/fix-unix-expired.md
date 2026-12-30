Bug fixes:
* Authentication unix let users log in whose account had expired
  (chage -E, on FreeBSD pw usermod -e). It concerns only a NewsCache that
  can read the password hashes: as root or, on some systems, in the group
  shadow.
