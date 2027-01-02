fun org.gradle.api.artifacts.dsl.RepositoryHandler.rewriteMavenCentral() {
    withType<org.gradle.api.artifacts.repositories.MavenArtifactRepository>().configureEach {
        val u = url.toString()
        if (u.contains("repo.maven.apache.org") || u.contains("repo1.maven.org")) {
            setUrl("https://mirrors.cloud.tencent.com/nexus/repository/maven-public/")
        }
    }
}

beforeSettings {
    pluginManagement.repositories {
        google()
        maven("https://mirrors.cloud.tencent.com/nexus/repository/maven-public/")
        maven("https://maven.aliyun.com/repository/gradle-plugin/")
        rewriteMavenCentral()
    }
    dependencyResolutionManagement.repositories.rewriteMavenCentral()
}

settingsEvaluated {
    pluginManagement.repositories.rewriteMavenCentral()
    dependencyResolutionManagement.repositories.rewriteMavenCentral()
}

allprojects {
    buildscript.repositories {
        google()
        maven("https://mirrors.cloud.tencent.com/nexus/repository/maven-public/")
        maven("https://maven.aliyun.com/repository/gradle-plugin/")
        rewriteMavenCentral()
    }
    repositories.rewriteMavenCentral()
}
