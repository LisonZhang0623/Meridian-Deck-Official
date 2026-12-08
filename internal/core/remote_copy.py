import hmac
import json
import os
import socket
import ssl
import stat
import sys
import tempfile
import threading
import time


def emit(message):
    print(message, flush=True)


def exit_on_disconnect():
    os.read(sys.stdin.fileno(), 1)
    os._exit(1)


def read_exact(connection, size):
    value = bytearray()
    while len(value) < size:
        chunk = connection.recv(size - len(value))
        if not chunk:
            raise EOFError()
        value.extend(chunk)
    return bytes(value)


def listen():
    try:
        listener = socket.socket(socket.AF_INET6)
        try:
            listener.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
            listener.bind(("::", 0))
        except OSError:
            listener.close()
            raise
    except OSError:
        listener = socket.socket(socket.AF_INET)
        listener.bind(("0.0.0.0", 0))
    listener.listen(4)
    return listener


def receive(config):
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    with tempfile.TemporaryDirectory() as directory:
        identity = os.path.join(directory, "identity.pem")
        fd = os.open(identity, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as file:
            file.write(config["cert"] + config["key"])
        context.load_cert_chain(identity)
    token = bytes.fromhex(config["token"])
    with listen() as listener:
        deadline = time.monotonic() + 12
        emit("ready " + str(listener.getsockname()[1]))
        while time.monotonic() < deadline:
            listener.settimeout(max(0.1, deadline - time.monotonic()))
            conn, _ = listener.accept()
            with conn:
                conn.settimeout(3)
                secure = None
                try:
                    secure = context.wrap_socket(conn, server_side=True)
                    if not hmac.compare_digest(read_exact(secure, len(token)), token):
                        secure.close()
                        continue
                except (OSError, EOFError):
                    if secure is not None:
                        secure.close()
                    continue
                with secure:
                    secure.settimeout(30)
                    flags = os.O_WRONLY | os.O_NOFOLLOW | os.O_NONBLOCK
                    with os.fdopen(os.open(config["path"], flags), "wb") as output:
                        info = os.fstat(output.fileno())
                        if not stat.S_ISREG(info.st_mode) or info.st_size != 0:
                            raise ValueError("invalid staging file")
                        emit("started")
                        secure.sendall(b"\0")
                        remaining = config["size"]
                        last = time.monotonic()
                        while remaining:
                            data = secure.recv(min(262144, remaining))
                            if not data:
                                raise EOFError()
                            output.write(data)
                            remaining -= len(data)
                            now = time.monotonic()
                            if now - last >= 0.15:
                                emit("bytes " + str(config["size"] - remaining))
                                last = now
                        output.flush()
                        os.fsync(output.fileno())
                    emit("done")
                    return
    raise TimeoutError()


def send(config):
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    # The only trust anchor is the certificate generated for this transfer.
    context.check_hostname = False
    context.load_verify_locations(cadata=config["cert"])
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    with os.fdopen(os.open(config["path"], flags), "rb") as source:
        original = os.fstat(source.fileno())
        if not stat.S_ISREG(original.st_mode) or original.st_size != config["size"]:
            emit("changed")
            return
        if int(original.st_mtime) != config["modified"]:
            emit("interrupted")
            return
        with socket.create_connection((config["host"], config["port"]), timeout=6) as conn:
            with context.wrap_socket(conn, server_hostname=config["host"]) as secure:
                secure.sendall(bytes.fromhex(config["token"]))
                if read_exact(secure, 1) != b"\0":
                    raise ValueError("invalid acknowledgement")
                emit("started")
                secure.settimeout(30)
                remaining = config["size"]
                while remaining:
                    data = source.read(min(262144, remaining))
                    if not data:
                        raise EOFError()
                    secure.sendall(data)
                    remaining -= len(data)
                if source.read(1) or os.fstat(source.fileno()).st_mtime_ns != original.st_mtime_ns:
                    emit("changed")
                    return
    emit("done")


config = json.loads(sys.stdin.buffer.readline())
threading.Thread(target=exit_on_disconnect, daemon=True).start()
try:
    (receive if config["mode"] == "receive" else send)(config)
except (OSError, EOFError, AttributeError, ValueError):
    emit("interrupted")
    sys.exit(1)
