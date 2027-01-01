pipeline {
    agent none

    triggers {
        // Devel build at 3am UTC (matches GitHub Actions devel.yml)
        // Devel image refresh at 4am UTC (matches docker.yml build-devel job daily schedule)
        cron('0 3 * * *\n0 4 * * *')
    }

    environment {
        PROJECT_NAME = 'casai'
        PROJECT_ORG = 'casapps'
        INTERNAL_NAME = 'casai'
        COVERAGE_MINIMUM = '60'
        // Configure the same shared absolute TMPDIR on every Jenkins agent; fallback is the agent HOME/.local/tmp.
        PROJECT_TMP_DIR = "${env.TMPDIR ?: env.HOME + '/.local/tmp'}/${PROJECT_ORG}/${INTERNAL_NAME}"
        BINDIR = "${PROJECT_TMP_DIR}/go/bin"
        RELDIR = "${PROJECT_TMP_DIR}/go/release"
        ARCHIVE_DIR = "binaries"
        // Jenkins Go caches use the canonical project temporary directory shared by agents.
        GO_CACHE = "${PROJECT_TMP_DIR}/go/mod"
        GO_BUILD = "${PROJECT_TMP_DIR}/go/build"

        // =========================================================================
        // GIT PROVIDER CONFIGURATION
        // Credential scope: GIT_CREDENTIALS_ID is only the credential ID, never the secret. The secret is bound with
        // withCredentials inside the stages that need it (registry login, release upload), which run only for branch 'main',
        // a tag or a release BUILD_TYPE. REQUIRED job setting: the multibranch source's "Discover pull requests from forks"
        // uses Trust: Nobody, so a fork pull request runs the TARGET branch's Jenkinsfile and its own code can never bind it
        // Uncomment ONE block below based on your git hosting platform
        // =========================================================================

        // ----- GITHUB (default) -----
        GIT_FQDN = 'github.com'
        // Jenkins credentials ID
        GIT_CREDENTIALS_ID = 'github-token'
        REGISTRY = "ghcr.io/${PROJECT_ORG}/${INTERNAL_NAME}".toLowerCase()
        DOCS_URL = "https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}/tree/main/docs"

        // ----- GITEA / FORGEJO (self-hosted) -----
        // GIT_FQDN = 'git.example.com'  // Your Gitea/Forgejo domain
        // GIT_CREDENTIALS_ID = 'gitea-token'  // Jenkins credentials ID
        // REGISTRY = "${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}".toLowerCase()
        // DOCS_URL = "https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}/src/branch/main/docs"

        // ----- GITLAB (gitlab.com or self-hosted) -----
        // GIT_FQDN = 'gitlab.com'  // or your self-hosted GitLab domain
        // GIT_CREDENTIALS_ID = 'gitlab-token'  // Jenkins credentials ID
        // REGISTRY = "registry.${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}".toLowerCase()
        // DOCS_URL = "https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}/-/tree/main/docs"

        // ----- DOCKER HUB OR ANOTHER THIRD-PARTY REGISTRY -----
        // Keep the provider block above; also set DOCKER_USERNAME here and add the DOCKER_TOKEN credential: the same tags are copied there

        // =========================================================================
    }

    stages {
        stage('Setup') {
            agent { label 'amd64' }
            steps {
                script {
                    // Determine build type and version
                    if ((env.TAG_NAME ?: '') ==~ /^(\d{14}|[vV]?\d+\.\d+\.\d+)-beta$/) {
                        // Beta build (a -beta tag: YYYYMMDDHHMMSS-beta or MAJOR.MINOR.PATCH-beta) - matches beta.yml
                        env.BUILD_TYPE = 'beta'
                        env.VERSION = env.TAG_NAME.replaceFirst('^[vV]', '')
                    } else if (env.TAG_NAME && !(env.TAG_NAME ==~ /^[vV]?\d+\.\d+\.\d+$/)) {
                        // Neither a stable tag nor a -beta tag: nothing is built or published
                        error("Tag '${env.TAG_NAME}' is not a release tag (MAJOR.MINOR.PATCH, optional leading v or V, or a -beta tag)")
                    } else if (env.TAG_NAME) {
                        // Release build (stable tag push) - matches release.yml
                        env.BUILD_TYPE = 'release'
                        env.VERSION = env.TAG_NAME.replaceFirst('^[vV]', '')
                    } else if (env.BRANCH_NAME == 'main') {
                        // Devel build - matches devel.yml
                        // Devel identity is the commit itself, not a stamped release.txt/timestamp version
                        env.BUILD_TYPE = 'devel'
                        env.VERSION = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    } else {
                        // Other branches exist only as change requests from forks or bots (the project's own branches are never pushed): dev build, never published
                        env.BUILD_TYPE = 'dev'
                        env.VERSION = sh(script: 'date -u +"%Y%m%d%H%M%S"', returnStdout: true).trim() + '-dev'
                    }
                    env.COMMIT_ID = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    env.BUILD_EPOCH = sh(script: 'date -u +%s', returnStdout: true).trim()
                    env.BUILD_DATE = sh(script: "date -u -d @${env.BUILD_EPOCH} +\"%Y-%m-%dT%H:%M:%SZ\"", returnStdout: true).trim()
                    // OFFICIAL_SITE (optional): site.txt wins; otherwise use Jenkins credentials or leave empty
                    // Never guess or assume - must be explicitly defined by user
                    env.OFFICIAL_SITE = sh(script: '''
                        if [ -f site.txt ]; then SITE="$(head -n 1 site.txt)"; else SITE="${OFFICIAL_SITE:-}"; fi
                        case "$SITE" in ''|http://*|https://*) ;; *) echo "OFFICIAL_SITE must be an http(s) URL" >&2; exit 1 ;; esac
                        if printf '%s' "$SITE" | grep -q '[^A-Za-z0-9._~:/?#@!&()*+,;=%-]'; then echo "OFFICIAL_SITE has characters outside a URL" >&2; exit 1; fi
                        printf '%s' "$SITE"
                    ''', returnStdout: true).trim()
                    env.LDFLAGS = "-s -w -X 'main.Version=${env.VERSION}' -X 'main.CommitID=${env.COMMIT_ID}' -X 'main.BuildEpoch=${env.BUILD_EPOCH}' -X 'main.OfficialSite=${env.OFFICIAL_SITE}'"
                }
                sh 'mkdir -p ${BINDIR} ${RELDIR} ${GO_CACHE} ${GO_BUILD}'
                echo "Build type: ${BUILD_TYPE}, Version: ${VERSION}"
            }
        }

        stage('Build Server') {
            parallel {
                // Linux
                stage('Linux AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-linux-amd64 ./src
                        '''
                    }
                }
                stage('Linux ARM64') {
                    agent { label 'arm64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-linux-arm64 ./src
                        '''
                    }
                }
                // Darwin (macOS)
                stage('Darwin AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-darwin-amd64 ./src
                        '''
                    }
                }
                stage('Darwin ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-darwin-arm64 ./src
                        '''
                    }
                }
                // Windows
                stage('Windows AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-windows-amd64.exe ./src
                        '''
                    }
                }
                stage('Windows ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-windows-arm64.exe ./src
                        '''
                    }
                }
                // FreeBSD
                stage('FreeBSD AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-freebsd-amd64 ./src
                        '''
                    }
                }
                stage('FreeBSD ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-freebsd-arm64 ./src
                        '''
                    }
                }
            }
        }


        stage('Lint') {
            agent { label 'amd64' }
            steps {
                sh '''
                    docker run --rm \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        casjaysdev/go:latest \
                        sh -c 'test -z "$(gofmt -l .)" && golangci-lint run ./... && go vet ./... && staticcheck ./... && if ls tests/*.sh >/dev/null 2>&1; then shellcheck tests/*.sh && shfmt -d -i 2 -ci tests/*.sh; fi'
                '''
            }
        }

        stage('Test') {
            agent { label 'amd64' }
            steps {
                // Coverage gate, the same 60% as the other providers: the profile goes to a temp dir, never into the workspace
                sh '''
                    mkdir -p "${PROJECT_TMP_DIR}/runs"
                    COVDIR=$(mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")
                    trap 'rm -rf "$COVDIR"' EXIT
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${COVDIR}:/cov \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e COVERAGE_MINIMUM=${COVERAGE_MINIMUM} \
                        casjaysdev/go:latest sh -c 'linux_deps=$(GOOS=linux GOARCH=amd64 go list -deps ./src) && if printf "%s\n" "$linux_deps" | grep -Eq "(^|/)goffi$"; then echo "Linux GUI dependency graph must not contain goffi" >&2; exit 1; fi && mkdir -p /cov/data && TMPDIR=/cov go test -v -cover ./... -args -test.gocoverdir=/cov/data && go tool covdata textfmt -i=/cov/data -o=/cov/coverage.out && coverage=$(go tool cover -func=/cov/coverage.out | awk "/^total:/ {gsub(\"%\", \"\", \$3); print \$3}") && echo "Coverage: ${coverage}% (minimum ${COVERAGE_MINIMUM}%)" && awk -v actual="$coverage" -v minimum="$COVERAGE_MINIMUM" "BEGIN { if (actual < minimum) exit 1 }"'
                '''
            }
        }

        // Security - matches the ci.yml security jobs (secret scan, workflow policy, vulnerability scan, image scan)
        stage('Security') {
            parallel {
                stage('Secret scan') {
                    agent { label 'amd64' }
                    steps {
                        // Scheduled (timer) and manual (user) builds scan the full history with verified results only;
                        // every other build scans the new commit with verified,unknown (the same contract as ci.yml)
                        script {
                            env.SCAN_FULL = (currentBuild.getBuildCauses('hudson.triggers.TimerTrigger$TimerTriggerCause') || currentBuild.getBuildCauses('hudson.model.Cause$UserIdCause')) ? 'true' : 'false'
                        }
                        sh '''
                            if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
                                git fetch --unshallow --tags
                            else
                                git fetch --all --tags
                            fi
                            if [ "${SCAN_FULL}" = true ]; then
                                SCAN_ARGS="--results=verified"
                            else
                                if [ -n "${CHANGE_TARGET:-}" ]; then
                                    SCAN_BASE=$(git merge-base "origin/${CHANGE_TARGET}" HEAD)
                                else
                                    SCAN_BASE="${GIT_PREVIOUS_COMMIT:-}"
                                fi
                                if [ -n "$SCAN_BASE" ]; then
                                    SCAN_ARGS="--since-commit ${SCAN_BASE} --results=verified,unknown"
                                else
                                    SCAN_ARGS="--results=verified"
                                fi
                            fi
                            docker run --rm -v ${WORKSPACE}:/repo -w /repo trufflesecurity/trufflehog@sha256:690ced359cf0dbb746e191ec3e418e0624aeb7af919944128137ce5220e0bdbf \
                                git file://. ${SCAN_ARGS} --exclude-paths=.github/trufflehog-exclude.txt --fail
                        '''
                    }
                }
                stage('Workflow policy') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            bad=$(grep -RnE '^[[:space:]]*(-[[:space:]]+)?uses:' .github/ .gitea/ .forgejo/ 2>/dev/null | grep -vE '@[0-9a-f]{40}([[:space:]]|$)|uses:[[:space:]]*[.]/' || true)
                            if [ -n "$bad" ]; then echo "unpinned actions found:"; echo "$bad"; exit 1; fi
                            bad=$(awk '
                              BEGIN { bs = sprintf("%c", 92) }
                              { line = $0; if (substr(line, length(line)) == bs) { buf = buf substr(line, 1, length(line) - 1); next }; line = buf line; buf = "" }
                              line ~ /docker run|docker[.]image[(]|agent[[:space:]]*[{][[:space:]]*docker|image[[:space:]]+[^[:space:]]/ {
                                n = split(line, t, /[[:space:]]+/)
                                for (i = 1; i <= n; i++) {
                                  r = t[i]; gsub("[^-A-Za-z0-9._/:@$]", "", r)
                                  if (r ~ "^[a-z0-9][a-z0-9._-]*([/][a-z0-9][a-z0-9._-]*)*(:[A-Za-z0-9._-]+)?(@sha256:[0-9a-f]+)?$" && r ~ "[/:]" && r !~ "@sha256:" && r != "casjaysdev/go:latest" && r !~ "^local/") print FILENAME ":" FNR ": " r
                                }
                              }
                            ' Jenkinsfile)
                            if [ -n "$bad" ]; then echo "unpinned images found:"; echo "$bad"; exit 1; fi
                        '''
                    }
                }
                stage('License policy') {
                    agent { label 'amd64' }
                    steps {
                        sh 'bash scripts/verify-licenses.sh'
                    }
                }
                stage('Vulnerability scan') {
                    when { expression { fileExists('go.sum') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                casjaysdev/go:latest \
                                govulncheck ./...
                        '''
                    }
                }
                stage('Image scan') {
                    when { expression { fileExists('docker/Dockerfile') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker build -t local/scan-target:ci -f docker/Dockerfile .
                            docker run --rm -v /var/run/docker.sock:/var/run/docker.sock aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36 \
                                image --exit-code 1 --severity CRITICAL,HIGH local/scan-target:ci
                        '''
                    }
                    post {
                        always {
                            sh 'docker rmi local/scan-target:ci || true'
                        }
                    }
                }
            }
        }

        // Stable Release - matches release.yml (tag push only)
        stage('Release: Stable') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'release' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done
                '''
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -e PROJECT_NAME=${PROJECT_NAME} \
                        -w /app \
                        casjaysdev/go:latest \
                        sh -c 'set -e; for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64 freebsd/amd64 freebsd/arm64; do GOOS=${platform%/*}; GOARCH=${platform#*/}; EXT=""; if [ "$GOOS" = windows ]; then EXT=.exe; fi; CASAI_RELEASE_GOOS="$GOOS" CASAI_RELEASE_GOARCH="$GOARCH" CASAI_RELEASE_BINARY="$PROJECT_TMP_DIR/go/release/$PROJECT_NAME-$GOOS-$GOARCH$EXT" GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags=releasecheck -v ./src/staticlink; done'
                '''
                sh '''

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='./src/server/server.db' --exclude='./src/server/server.db-wal' --exclude='./src/server/server.db-shm' \
                        --exclude='.forgejo' --exclude='.claude/settings.local.json' --exclude='.claude/*.lock' --exclude='.claude/backups' --exclude='.claude/cache' --exclude='.claude/history.jsonl' --exclude='.cursor/settings.json' --exclude='.windsurf/settings.json' --exclude='CLAUDE.local.md' --exclude='./volumes' --exclude='releases' --exclude='binaries' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        casjaysdev/go:latest \
                        cyclonedx-gomod app -json -output ${RELDIR}/${PROJECT_NAME}-bom.json
                '''
                sh '''
                    # Consolidated sha256.txt/sha512.txt over every release asset (version.txt,
                    # binaries, source archive, SBOM) - the file list is pre-captured so both checksum
                    # files cover the identical asset set and never hash each other or themselves;
                    # the updater downloads sha256.txt and verifies the matching line before installing
                    ( cd ${RELDIR} && set -- * && sha256sum "$@" > sha256.txt && sha512sum "$@" > sha512.txt )
                '''
                sh 'mkdir -p "${ARCHIVE_DIR}" && cp -a "${RELDIR}/." "${ARCHIVE_DIR}/"'
                archiveArtifacts artifacts: "${ARCHIVE_DIR}/*", fingerprint: true
            }
        }

        // Beta Release - matches beta.yml (*-beta tag only)
        stage('Release: Beta') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'beta' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done
                '''
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -e PROJECT_NAME=${PROJECT_NAME} \
                        -w /app \
                        casjaysdev/go:latest \
                        sh -c 'set -e; for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64 freebsd/amd64 freebsd/arm64; do GOOS=${platform%/*}; GOARCH=${platform#*/}; EXT=""; if [ "$GOOS" = windows ]; then EXT=.exe; fi; CASAI_RELEASE_GOOS="$GOOS" CASAI_RELEASE_GOARCH="$GOARCH" CASAI_RELEASE_BINARY="$PROJECT_TMP_DIR/go/release/$PROJECT_NAME-$GOOS-$GOARCH$EXT" GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags=releasecheck -v ./src/staticlink; done'
                '''
                sh '''

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='./src/server/server.db' --exclude='./src/server/server.db-wal' --exclude='./src/server/server.db-shm' \
                        --exclude='.forgejo' --exclude='.claude/settings.local.json' --exclude='.claude/*.lock' --exclude='.claude/backups' --exclude='.claude/cache' --exclude='.claude/history.jsonl' --exclude='.cursor/settings.json' --exclude='.windsurf/settings.json' --exclude='CLAUDE.local.md' --exclude='./volumes' --exclude='releases' --exclude='binaries' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        casjaysdev/go:latest \
                        cyclonedx-gomod app -json -output ${RELDIR}/${PROJECT_NAME}-bom.json
                '''
                sh '''
                    # Consolidated sha256.txt/sha512.txt over every release asset (version.txt,
                    # binaries, source archive, SBOM) - the file list is pre-captured so both checksum
                    # files cover the identical asset set and never hash each other or themselves;
                    # the updater downloads sha256.txt and verifies the matching line before installing
                    ( cd ${RELDIR} && set -- * && sha256sum "$@" > sha256.txt && sha512sum "$@" > sha512.txt )
                '''
                sh 'mkdir -p "${ARCHIVE_DIR}" && cp -a "${RELDIR}/." "${ARCHIVE_DIR}/"'
                archiveArtifacts artifacts: "${ARCHIVE_DIR}/*", fingerprint: true
            }
        }

        // Devel Release - matches devel.yml (main + scheduled)
        stage('Release: Devel') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'devel' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done
                '''
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -e PROJECT_NAME=${PROJECT_NAME} \
                        -w /app \
                        casjaysdev/go:latest \
                        sh -c 'set -e; for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64 freebsd/amd64 freebsd/arm64; do GOOS=${platform%/*}; GOARCH=${platform#*/}; EXT=""; if [ "$GOOS" = windows ]; then EXT=.exe; fi; CASAI_RELEASE_GOOS="$GOOS" CASAI_RELEASE_GOARCH="$GOARCH" CASAI_RELEASE_BINARY="$PROJECT_TMP_DIR/go/release/$PROJECT_NAME-$GOOS-$GOARCH$EXT" GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags=releasecheck -v ./src/staticlink; done'
                '''
                sh '''

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='./src/server/server.db' --exclude='./src/server/server.db-wal' --exclude='./src/server/server.db-shm' \
                        --exclude='.forgejo' --exclude='.claude/settings.local.json' --exclude='.claude/*.lock' --exclude='.claude/backups' --exclude='.claude/cache' --exclude='.claude/history.jsonl' --exclude='.cursor/settings.json' --exclude='.windsurf/settings.json' --exclude='CLAUDE.local.md' --exclude='./volumes' --exclude='releases' --exclude='binaries' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOFLAGS=-buildvcs=false \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        casjaysdev/go:latest \
                        cyclonedx-gomod app -json -output ${RELDIR}/${PROJECT_NAME}-bom.json
                '''
                sh '''
                    # Consolidated sha256.txt/sha512.txt over every release asset (version.txt,
                    # binaries, source archive, SBOM) - the file list is pre-captured so both checksum
                    # files cover the identical asset set and never hash each other or themselves;
                    # the updater downloads sha256.txt and verifies the matching line before installing
                    ( cd ${RELDIR} && set -- * && sha256sum "$@" > sha256.txt && sha512sum "$@" > sha512.txt )
                '''
                sh 'mkdir -p "${ARCHIVE_DIR}" && cp -a "${RELDIR}/." "${ARCHIVE_DIR}/"'
                archiveArtifacts artifacts: "${ARCHIVE_DIR}/*", fingerprint: true
            }
        }

        // Docker - matches docker.yml (eligible code-changing pushes to main, version tags and *-beta tags; documentation-only pushes are skipped)
        stage('Docker') {
            agent { label 'amd64' }
            when {
                anyOf {
                    branch 'main'
                    buildingTag()
                }
            }
            steps {
                script {
                    def tags = "-t ${REGISTRY}:${COMMIT_ID}"

                    if (env.BUILD_TYPE == 'release') {
                        // Release tag - version, latest, YYMM
                        def yymm = new Date().format('yyMM')
                        tags += " -t ${REGISTRY}:${VERSION}"
                        tags += " -t ${REGISTRY}:latest"
                        tags += " -t ${REGISTRY}:${yymm}"
                    } else if (env.BUILD_TYPE == 'beta') {
                        // *-beta tag - beta
                        tags += " -t ${REGISTRY}:beta"
                    }
                    // `:devel` is never tagged here — the dedicated "Docker Devel" stage
                    // below builds it from docker/Dockerfile.dev

                    // Login to container registry
                    // Works with: ghcr.io, registry.gitlab.com, gitea/forgejo, docker.io
                    withCredentials([string(credentialsId: env.GIT_CREDENTIALS_ID, variable: 'GIT_TOKEN')]) {
                        sh """
                            echo "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                        """
                    }

                    sh '''
                        docker build --platform linux/amd64 -t local/casai-standard:ci -f docker/Dockerfile .
                        docker run --rm --entrypoint sh local/casai-standard:ci -c 'for c in bash curl tini; do command -v "$c" || exit 1; done'
                        docker run --detach --rm --name casai-standard-check local/casai-standard:ci >/dev/null
                        trap 'docker stop casai-standard-check >/dev/null 2>&1 || true' EXIT
                        attempt=0
                        while [ "$attempt" -lt 600 ]; do
                            status=$(docker inspect --format '{{.State.Health.Status}}' casai-standard-check 2>/dev/null || true)
                            [ "$status" = healthy ] && break
                            [ "$status" != unhealthy ] || { echo 'standard image health check failed' >&2; exit 1; }
                            attempt=$((attempt + 1))
                            sleep 2
                        done
                        [ "$status" = healthy ] || { echo 'standard image did not become healthy' >&2; exit 1; }
                    '''

                    // Build multi-arch with OCI manifest annotations
                    sh """
                        docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                        docker buildx build \
                            -f docker/Dockerfile \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${VERSION}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --build-arg PROJECT_ORG="${PROJECT_ORG}" \
                            --build-arg PROJECT_NAME="${PROJECT_NAME}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - standard image (alpine)" \
                            --annotation "manifest:org.opencontainers.image.licenses=GPL-3.0-or-later" \
                            --annotation "manifest:org.opencontainers.image.version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:maintainer=casapps" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            ${tags} \
                            --push \
                            .
                    """
                    if (env.DOCKER_USERNAME) {
                        withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')]) {
                            sh """
                                printf '%s' "\$DOCKER_TOKEN" | docker login "\${DOCKER_REGISTRY:-docker.io}" -u "\$DOCKER_USERNAME" --password-stdin
                                DEST="\$(printf '%s' "\${DOCKER_REGISTRY:-docker.io}/\${DOCKER_ORG:-\$DOCKER_USERNAME}/${INTERNAL_NAME}" | tr '[:upper:]' '[:lower:]')"
                                for ref in ${tags}; do [ "\$ref" = -t ] || docker buildx imagetools create -t "\$DEST:\${ref##*:}" "\$ref"; done
                            """
                        }
                    }
                }
            }
        }

        // Docker Devel - matches docker.yml build-devel job (eligible code-changing push to main + daily 4am cron)
        stage('Docker Devel') {
            agent { label 'amd64' }
            when {
                branch 'main'
            }
            steps {
                script {
                    // Login to container registry
                    withCredentials([string(credentialsId: env.GIT_CREDENTIALS_ID, variable: 'GIT_TOKEN')]) {
                        sh """
                            echo "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                        """
                    }

                    sh '''
                        docker build --platform linux/amd64 -t local/casai-devel:ci -f docker/Dockerfile.dev .
                        docker run --rm --entrypoint sh local/casai-devel:ci -c 'for c in bash curl git tini; do command -v "$c" || exit 1; done'
                        docker run --detach --rm --name casai-devel-check local/casai-devel:ci >/dev/null
                        trap 'docker stop casai-devel-check >/dev/null 2>&1 || true' EXIT
                        attempt=0
                        while [ "$attempt" -lt 600 ]; do
                            status=$(docker inspect --format '{{.State.Health.Status}}' casai-devel-check 2>/dev/null || true)
                            [ "$status" = healthy ] && break
                            [ "$status" != unhealthy ] || { echo 'development image health check failed' >&2; exit 1; }
                            attempt=$((attempt + 1))
                            sleep 2
                        done
                        [ "$status" = healthy ] || { echo 'development image did not become healthy' >&2; exit 1; }
                    '''

                    // Build multi-arch devel image from Dockerfile.dev with a single static :devel tag
                    sh """
                        docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                        docker buildx build \
                            -f docker/Dockerfile.dev \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${COMMIT_ID}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --build-arg PROJECT_ORG="${PROJECT_ORG}" \
                            --build-arg PROJECT_NAME="${PROJECT_NAME}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - development image (alpine, debug mode)" \
                            --annotation "manifest:org.opencontainers.image.licenses=GPL-3.0-or-later" \
                            --annotation "manifest:org.opencontainers.image.version=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:maintainer=casapps" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            -t ${REGISTRY}:devel \
                            --push \
                            .
                    """
                    if (env.DOCKER_USERNAME) {
                        withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')]) {
                            sh """
                                printf '%s' "\$DOCKER_TOKEN" | docker login "\${DOCKER_REGISTRY:-docker.io}" -u "\$DOCKER_USERNAME" --password-stdin
                                DEST="\$(printf '%s' "\${DOCKER_REGISTRY:-docker.io}/\${DOCKER_ORG:-\$DOCKER_USERNAME}/${INTERNAL_NAME}" | tr '[:upper:]' '[:lower:]')"
                                for ref in ${REGISTRY}:devel; do [ "\$ref" = -t ] || docker buildx imagetools create -t "\$DEST:\${ref##*:}" "\$ref"; done
                            """
                        }
                    }
                }
            }
        }

    }

    post {
        always {
            // Removes the disposable workspace, the binaries/ staging included, after archiveArtifacts.
            cleanWs()
        }
    }
}
