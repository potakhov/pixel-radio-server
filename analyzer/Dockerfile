# The analyzer service: scans the music folder, analyzes new tracks on the CPU (Discogs-EffNet under onnxruntime,
# ffmpeg) and uploads them to the server (watch.py). Built for amd64 and arm64.
#
# The model files aren't in the image: they're downloaded on first start into the data folder (/data/models), from
# the Music Technology Group (UPF), under their license (CC BY-NC-SA 4.0); see NOTICE.
FROM python:3.12-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY requirements-cpu.txt .
RUN pip install --no-cache-dir -r requirements-cpu.txt

COPY entrypoint.sh /usr/local/bin/entrypoint
COPY effnet.py analyze.py scan.py push.py watch.py graph.py test_analyze.py test_graph.py test_scan.py test_watch.py ./

# ORT_DISABLE_TELEMETRY: onnxruntime otherwise makes outbound telemetry connections at import.
# It runs as PUID:PGID (default 1000:1000): the same user as the server, so it can read the server's worker token.
ENV PYTHONUNBUFFERED=1 ORT_DISABLE_TELEMETRY=1 DATA_DIR=/data MODELS_DIR=/data/models MUSIC_ROOT=/music \
    PUID=1000 PGID=1000
ENTRYPOINT ["/usr/local/bin/entrypoint"]
CMD ["python", "/app/watch.py"]
