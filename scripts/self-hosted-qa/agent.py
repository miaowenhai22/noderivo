"""Feed a one-use node token to the unmodified interactive installer without logging it."""
import os
import pty
import select
import sys
import termios
import time

origin = sys.argv[1] if len(sys.argv) == 2 else "https://console.qa.test"
token = sys.stdin.buffer.read().strip()
assert len(token) >= 32
pid, fd = pty.fork()
if pid == 0:
    os.execvp("sh", ["sh", "install-agent.sh", "--server", origin])
buf = b""
while b"Paste the Agent Token" not in buf:
    if not select.select([fd], [], [], 90)[0]:
        sys.exit("No installer prompt")
    buf += os.read(fd, 4096)
for _ in range(100):
    if not termios.tcgetattr(fd)[3] & termios.ECHO:
        break
    time.sleep(.05)
else:
    sys.exit("Terminal echo enabled")
os.write(fd, token + b"\n")
while True:
    try:
        if not os.read(fd, 4096):
            break
    except OSError:
        break
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
