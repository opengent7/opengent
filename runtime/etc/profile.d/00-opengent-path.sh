# OpenGent R8: keep /opt/opengent/bin ahead of /usr/local/bin in login and
# interactive shells so Agent wrapper scripts (personal subscription login
# guard) are never shadowed by /etc/profile resetting PATH.
case "$PATH" in
  /opt/opengent/bin:*) ;;
  *) PATH="/opt/opengent/bin${PATH:+:$PATH}" ;;
esac
export PATH
