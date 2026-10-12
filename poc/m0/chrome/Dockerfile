# M0 PoC：在 Runtime 镜像上预装 T3 固定版本的 chrome-headless-shell 及其依赖（验证项 5，无头 Chrome）
FROM og-runtime:m0
ARG CHROME_VERSION=154.0.8037.92
ARG CHROME_SHA256=636aa5c79f2693632e9921b8bbb050038ba11672e02346c06c20f991aed096f9
RUN apt-get update && apt-get install -y --no-install-recommends unzip \
      libnss3 libglib2.0-0t64 libatk1.0-0t64 libatk-bridge2.0-0t64 libatspi2.0-0t64 libdbus-1-3 \
      libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxrandr2 libxkbcommon0 libgbm1 libasound2t64 libexpat1 fonts-liberation \
 && rm -rf /var/lib/apt/lists/* \
 && curl -fsSL -o /tmp/chs.zip "https://storage.googleapis.com/chrome-for-testing-public/${CHROME_VERSION}/linux64/chrome-headless-shell-linux64.zip" \
 && echo "${CHROME_SHA256}  /tmp/chs.zip" | sha256sum -c - \
 && unzip -q /tmp/chs.zip -d /opt && rm /tmp/chs.zip
