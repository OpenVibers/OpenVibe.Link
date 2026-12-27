#!/usr/bin/env python3
"""A stand-in for the computer plugin's live screen in the Agent tests, while the person holds a desk from it (plan
item 22): it records each screen_stream value it receives (config.record) and refuses a start or stop the core marks
as another machine's grant (by machine), as the computer plugin does while a desk is taken over from that live screen."""
import json
import sys

record = None


def send(obj):
    print(json.dumps(obj, separators=(",", ":")), flush=True)


for raw in sys.stdin:
    try:
        msg = json.loads(raw)
    except ValueError:
        continue
    op = msg.get("op")
    if op == "hello":
        record = (msg.get("config") or {}).get("record")
        send({"op": "describe", "driver": "screenheld", "version": "1", "capabilities": {"screen": {}}})
        if msg.get("probe"):
            continue
        send({"op": "ready"})
    elif op == "command":
        value = msg.get("value") or {}
        if record:
            with open(record, "a") as f:
                f.write(json.dumps({"id": msg.get("id"), "value": value}, separators=(",", ":")) + "\n")
        if value.get("by") == "machine":
            send({"op": "nack", "id": msg.get("id"), "fault_code": "not_allowed",
                  "message": "the person took over a desk from this live screen"})
        elif value.get("action") == "start":
            send({"op": "ack", "id": msg.get("id"), "data": {"streaming": True, "sid": "s1", "desk": "desk-a"}})
        else:
            send({"op": "ack", "id": msg.get("id"), "data": {"streaming": False, "stopped": True}})
