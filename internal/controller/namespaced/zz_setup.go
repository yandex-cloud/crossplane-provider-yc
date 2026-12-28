/*
Copyright 2022 YANDEX LLC
This is modified version of the software, made by the Crossplane Authors
and available at: https://github.com/crossplane-contrib/provider-jet-template

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/crossplane/upjet/v2/pkg/controller"

	backendgroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/alb/backendgroup"
	httprouter "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/alb/httprouter"
	loadbalancer "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/alb/loadbalancer"
	targetgroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/alb/targetgroup"
	virtualhost "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/alb/virtualhost"
	origingroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/cdn/origingroup"
	resource "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/cdn/resource"
	certificate "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/cm/certificate"
	certificateiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/cm/certificateiambinding"
	certificateiammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/cm/certificateiammember"
	disk "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/disk"
	diskiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/diskiambinding"
	diskplacementgroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/diskplacementgroup"
	diskplacementgroupiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/diskplacementgroupiambinding"
	filesystem "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/filesystem"
	filesystemiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/filesystemiambinding"
	gpucluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/gpucluster"
	gpuclusteriambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/gpuclusteriambinding"
	image "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/image"
	imageiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/imageiambinding"
	instance "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/instance"
	instancegroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/instancegroup"
	instanceiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/instanceiambinding"
	placementgroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/placementgroup"
	placementgroupiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/placementgroupiambinding"
	snapshot "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/snapshot"
	snapshotiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/snapshotiambinding"
	snapshotschedule "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/snapshotschedule"
	snapshotscheduleiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/compute/snapshotscheduleiambinding"
	registry "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/container/registry"
	repository "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/container/repository"
	endpoint "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/datatransfer/endpoint"
	transfer "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/datatransfer/transfer"
	recordset "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/dns/recordset"
	zone "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/dns/zone"
	zoneiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/dns/zoneiambinding"
	cloudiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/cloudiambinding"
	cloudiammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/cloudiammember"
	folderiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/folderiambinding"
	folderiammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/folderiammember"
	groupiammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/groupiammember"
	organizationiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/organizationiambinding"
	serviceaccount "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/serviceaccount"
	serviceaccountapikey "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/serviceaccountapikey"
	serviceaccountiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/serviceaccountiambinding"
	serviceaccountiammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/serviceaccountiammember"
	serviceaccountkey "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/serviceaccountkey"
	serviceaccountstaticaccesskey "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/iam/serviceaccountstaticaccesskey"
	symmetrickey "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/kms/symmetrickey"
	symmetrickeyiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/kms/symmetrickeyiambinding"
	cluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/kubernetes/cluster"
	clusteriambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/kubernetes/clusteriambinding"
	clusteriammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/kubernetes/clusteriammember"
	nodegroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/kubernetes/nodegroup"
	networkloadbalancer "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/lb/networkloadbalancer"
	targetgrouplb "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/lb/targetgroup"
	clickhousecluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/clickhousecluster"
	kafkacluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/kafkacluster"
	kafkaclusterchangefreeze "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/kafkaclusterchangefreeze"
	kafkaclusteriambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/kafkaclusteriambinding"
	kafkaconnector "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/kafkaconnector"
	kafkatopic "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/kafkatopic"
	kafkauser "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/kafkauser"
	mongodbbackupretentionpolicy "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mongodbbackupretentionpolicy"
	mongodbcluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mongodbcluster"
	mongodbclusterchangefreeze "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mongodbclusterchangefreeze"
	mongodbclusteriambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mongodbclusteriambinding"
	mongodbdatabase "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mongodbdatabase"
	mongodbuser "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mongodbuser"
	mysqlcluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mysqlcluster"
	mysqldatabase "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mysqldatabase"
	mysqluser "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/mysqluser"
	opensearchcluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/opensearchcluster"
	opensearchclusterchangefreeze "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/opensearchclusterchangefreeze"
	opensearchclusteriambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/opensearchclusteriambinding"
	postgresqlcluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/postgresqlcluster"
	postgresqldatabase "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/postgresqldatabase"
	postgresqluser "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/postgresqluser"
	rediscluster "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/mdb/rediscluster"
	queue "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/message/queue"
	group "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/organizationmanager/group"
	samlfederation "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/organizationmanager/samlfederation"
	samlfederationuseraccount "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/organizationmanager/samlfederationuseraccount"
	providerconfig "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/providerconfig"
	cloud "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/resourcemanager/cloud"
	folder "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/resourcemanager/folder"
	bucket "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/storage/bucket"
	object "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/storage/object"
	address "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/address"
	defaultsecuritygroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/defaultsecuritygroup"
	gateway "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/gateway"
	network "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/network"
	routetable "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/routetable"
	securitygroup "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/securitygroup"
	securitygrouprule "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/securitygrouprule"
	subnet "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/vpc/subnet"
	databasededicated "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/ydb/databasededicated"
	databaseiambinding "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/ydb/databaseiambinding"
	databaseiammember "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/ydb/databaseiammember"
	databaseserverless "github.com/yandex-cloud/crossplane-provider-yc/internal/controller/namespaced/ydb/databaseserverless"
)

// Setup creates all controllers with the supplied logger and adds them to
// the supplied manager.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	for _, setup := range []func(ctrl.Manager, controller.Options) error{
		backendgroup.Setup,
		httprouter.Setup,
		loadbalancer.Setup,
		targetgroup.Setup,
		virtualhost.Setup,
		origingroup.Setup,
		resource.Setup,
		certificate.Setup,
		certificateiambinding.Setup,
		certificateiammember.Setup,
		disk.Setup,
		diskiambinding.Setup,
		diskplacementgroup.Setup,
		diskplacementgroupiambinding.Setup,
		filesystem.Setup,
		filesystemiambinding.Setup,
		gpucluster.Setup,
		gpuclusteriambinding.Setup,
		image.Setup,
		imageiambinding.Setup,
		instance.Setup,
		instancegroup.Setup,
		instanceiambinding.Setup,
		placementgroup.Setup,
		placementgroupiambinding.Setup,
		snapshot.Setup,
		snapshotiambinding.Setup,
		snapshotschedule.Setup,
		snapshotscheduleiambinding.Setup,
		registry.Setup,
		repository.Setup,
		endpoint.Setup,
		transfer.Setup,
		recordset.Setup,
		zone.Setup,
		zoneiambinding.Setup,
		cloudiambinding.Setup,
		cloudiammember.Setup,
		folderiambinding.Setup,
		folderiammember.Setup,
		groupiammember.Setup,
		organizationiambinding.Setup,
		serviceaccount.Setup,
		serviceaccountapikey.Setup,
		serviceaccountiambinding.Setup,
		serviceaccountiammember.Setup,
		serviceaccountkey.Setup,
		serviceaccountstaticaccesskey.Setup,
		symmetrickey.Setup,
		symmetrickeyiambinding.Setup,
		cluster.Setup,
		clusteriambinding.Setup,
		clusteriammember.Setup,
		nodegroup.Setup,
		networkloadbalancer.Setup,
		targetgrouplb.Setup,
		clickhousecluster.Setup,
		kafkacluster.Setup,
		kafkaclusterchangefreeze.Setup,
		kafkaclusteriambinding.Setup,
		kafkaconnector.Setup,
		kafkatopic.Setup,
		kafkauser.Setup,
		mongodbbackupretentionpolicy.Setup,
		mongodbcluster.Setup,
		mongodbclusterchangefreeze.Setup,
		mongodbclusteriambinding.Setup,
		mongodbdatabase.Setup,
		mongodbuser.Setup,
		mysqlcluster.Setup,
		mysqldatabase.Setup,
		mysqluser.Setup,
		opensearchcluster.Setup,
		opensearchclusterchangefreeze.Setup,
		opensearchclusteriambinding.Setup,
		postgresqlcluster.Setup,
		postgresqldatabase.Setup,
		postgresqluser.Setup,
		rediscluster.Setup,
		queue.Setup,
		group.Setup,
		samlfederation.Setup,
		samlfederationuseraccount.Setup,
		providerconfig.Setup,
		cloud.Setup,
		folder.Setup,
		bucket.Setup,
		object.Setup,
		address.Setup,
		defaultsecuritygroup.Setup,
		gateway.Setup,
		network.Setup,
		routetable.Setup,
		securitygroup.Setup,
		securitygrouprule.Setup,
		subnet.Setup,
		databasededicated.Setup,
		databaseiambinding.Setup,
		databaseiammember.Setup,
		databaseserverless.Setup,
	} {
		if err := setup(mgr, o); err != nil {
			return err
		}
	}
	return nil
}

// SetupGated creates all controllers with the supplied logger and adds them to
// the supplied manager gated.
func SetupGated(mgr ctrl.Manager, o controller.Options) error {
	for _, setup := range []func(ctrl.Manager, controller.Options) error{
		backendgroup.SetupGated,
		httprouter.SetupGated,
		loadbalancer.SetupGated,
		targetgroup.SetupGated,
		virtualhost.SetupGated,
		origingroup.SetupGated,
		resource.SetupGated,
		certificate.SetupGated,
		certificateiambinding.SetupGated,
		certificateiammember.SetupGated,
		disk.SetupGated,
		diskiambinding.SetupGated,
		diskplacementgroup.SetupGated,
		diskplacementgroupiambinding.SetupGated,
		filesystem.SetupGated,
		filesystemiambinding.SetupGated,
		gpucluster.SetupGated,
		gpuclusteriambinding.SetupGated,
		image.SetupGated,
		imageiambinding.SetupGated,
		instance.SetupGated,
		instancegroup.SetupGated,
		instanceiambinding.SetupGated,
		placementgroup.SetupGated,
		placementgroupiambinding.SetupGated,
		snapshot.SetupGated,
		snapshotiambinding.SetupGated,
		snapshotschedule.SetupGated,
		snapshotscheduleiambinding.SetupGated,
		registry.SetupGated,
		repository.SetupGated,
		endpoint.SetupGated,
		transfer.SetupGated,
		recordset.SetupGated,
		zone.SetupGated,
		zoneiambinding.SetupGated,
		cloudiambinding.SetupGated,
		cloudiammember.SetupGated,
		folderiambinding.SetupGated,
		folderiammember.SetupGated,
		groupiammember.SetupGated,
		organizationiambinding.SetupGated,
		serviceaccount.SetupGated,
		serviceaccountapikey.SetupGated,
		serviceaccountiambinding.SetupGated,
		serviceaccountiammember.SetupGated,
		serviceaccountkey.SetupGated,
		serviceaccountstaticaccesskey.SetupGated,
		symmetrickey.SetupGated,
		symmetrickeyiambinding.SetupGated,
		cluster.SetupGated,
		clusteriambinding.SetupGated,
		clusteriammember.SetupGated,
		nodegroup.SetupGated,
		networkloadbalancer.SetupGated,
		targetgrouplb.SetupGated,
		clickhousecluster.SetupGated,
		kafkacluster.SetupGated,
		kafkaclusterchangefreeze.SetupGated,
		kafkaclusteriambinding.SetupGated,
		kafkaconnector.SetupGated,
		kafkatopic.SetupGated,
		kafkauser.SetupGated,
		mongodbbackupretentionpolicy.SetupGated,
		mongodbcluster.SetupGated,
		mongodbclusterchangefreeze.SetupGated,
		mongodbclusteriambinding.SetupGated,
		mongodbdatabase.SetupGated,
		mongodbuser.SetupGated,
		mysqlcluster.SetupGated,
		mysqldatabase.SetupGated,
		mysqluser.SetupGated,
		opensearchcluster.SetupGated,
		opensearchclusterchangefreeze.SetupGated,
		opensearchclusteriambinding.SetupGated,
		postgresqlcluster.SetupGated,
		postgresqldatabase.SetupGated,
		postgresqluser.SetupGated,
		rediscluster.SetupGated,
		queue.SetupGated,
		group.SetupGated,
		samlfederation.SetupGated,
		samlfederationuseraccount.SetupGated,
		providerconfig.SetupGated,
		cloud.SetupGated,
		folder.SetupGated,
		bucket.SetupGated,
		object.SetupGated,
		address.SetupGated,
		defaultsecuritygroup.SetupGated,
		gateway.SetupGated,
		network.SetupGated,
		routetable.SetupGated,
		securitygroup.SetupGated,
		securitygrouprule.SetupGated,
		subnet.SetupGated,
		databasededicated.SetupGated,
		databaseiambinding.SetupGated,
		databaseiammember.SetupGated,
		databaseserverless.SetupGated,
	} {
		if err := setup(mgr, o); err != nil {
			return err
		}
	}
	return nil
}

// SetupWebhookWithManager registers conversion webhooks for all resource kinds in the group.
func SetupWebhookWithManager(mgr ctrl.Manager) error {
	for _, setup := range []func(ctrl.Manager) error{
		backendgroup.SetupWebhookWithManager,
		httprouter.SetupWebhookWithManager,
		loadbalancer.SetupWebhookWithManager,
		targetgroup.SetupWebhookWithManager,
		virtualhost.SetupWebhookWithManager,
		origingroup.SetupWebhookWithManager,
		resource.SetupWebhookWithManager,
		certificate.SetupWebhookWithManager,
		certificateiambinding.SetupWebhookWithManager,
		certificateiammember.SetupWebhookWithManager,
		disk.SetupWebhookWithManager,
		diskiambinding.SetupWebhookWithManager,
		diskplacementgroup.SetupWebhookWithManager,
		diskplacementgroupiambinding.SetupWebhookWithManager,
		filesystem.SetupWebhookWithManager,
		filesystemiambinding.SetupWebhookWithManager,
		gpucluster.SetupWebhookWithManager,
		gpuclusteriambinding.SetupWebhookWithManager,
		image.SetupWebhookWithManager,
		imageiambinding.SetupWebhookWithManager,
		instance.SetupWebhookWithManager,
		instancegroup.SetupWebhookWithManager,
		instanceiambinding.SetupWebhookWithManager,
		placementgroup.SetupWebhookWithManager,
		placementgroupiambinding.SetupWebhookWithManager,
		snapshot.SetupWebhookWithManager,
		snapshotiambinding.SetupWebhookWithManager,
		snapshotschedule.SetupWebhookWithManager,
		snapshotscheduleiambinding.SetupWebhookWithManager,
		registry.SetupWebhookWithManager,
		repository.SetupWebhookWithManager,
		endpoint.SetupWebhookWithManager,
		transfer.SetupWebhookWithManager,
		recordset.SetupWebhookWithManager,
		zone.SetupWebhookWithManager,
		zoneiambinding.SetupWebhookWithManager,
		cloudiambinding.SetupWebhookWithManager,
		cloudiammember.SetupWebhookWithManager,
		folderiambinding.SetupWebhookWithManager,
		folderiammember.SetupWebhookWithManager,
		groupiammember.SetupWebhookWithManager,
		organizationiambinding.SetupWebhookWithManager,
		serviceaccount.SetupWebhookWithManager,
		serviceaccountapikey.SetupWebhookWithManager,
		serviceaccountiambinding.SetupWebhookWithManager,
		serviceaccountiammember.SetupWebhookWithManager,
		serviceaccountkey.SetupWebhookWithManager,
		serviceaccountstaticaccesskey.SetupWebhookWithManager,
		symmetrickey.SetupWebhookWithManager,
		symmetrickeyiambinding.SetupWebhookWithManager,
		cluster.SetupWebhookWithManager,
		clusteriambinding.SetupWebhookWithManager,
		clusteriammember.SetupWebhookWithManager,
		nodegroup.SetupWebhookWithManager,
		networkloadbalancer.SetupWebhookWithManager,
		targetgrouplb.SetupWebhookWithManager,
		clickhousecluster.SetupWebhookWithManager,
		kafkacluster.SetupWebhookWithManager,
		kafkaclusterchangefreeze.SetupWebhookWithManager,
		kafkaclusteriambinding.SetupWebhookWithManager,
		kafkaconnector.SetupWebhookWithManager,
		kafkatopic.SetupWebhookWithManager,
		kafkauser.SetupWebhookWithManager,
		mongodbbackupretentionpolicy.SetupWebhookWithManager,
		mongodbcluster.SetupWebhookWithManager,
		mongodbclusterchangefreeze.SetupWebhookWithManager,
		mongodbclusteriambinding.SetupWebhookWithManager,
		mongodbdatabase.SetupWebhookWithManager,
		mongodbuser.SetupWebhookWithManager,
		mysqlcluster.SetupWebhookWithManager,
		mysqldatabase.SetupWebhookWithManager,
		mysqluser.SetupWebhookWithManager,
		opensearchcluster.SetupWebhookWithManager,
		opensearchclusterchangefreeze.SetupWebhookWithManager,
		opensearchclusteriambinding.SetupWebhookWithManager,
		postgresqlcluster.SetupWebhookWithManager,
		postgresqldatabase.SetupWebhookWithManager,
		postgresqluser.SetupWebhookWithManager,
		rediscluster.SetupWebhookWithManager,
		queue.SetupWebhookWithManager,
		group.SetupWebhookWithManager,
		samlfederation.SetupWebhookWithManager,
		samlfederationuseraccount.SetupWebhookWithManager,
		providerconfig.SetupWebhookWithManager,
		cloud.SetupWebhookWithManager,
		folder.SetupWebhookWithManager,
		bucket.SetupWebhookWithManager,
		object.SetupWebhookWithManager,
		address.SetupWebhookWithManager,
		defaultsecuritygroup.SetupWebhookWithManager,
		gateway.SetupWebhookWithManager,
		network.SetupWebhookWithManager,
		routetable.SetupWebhookWithManager,
		securitygroup.SetupWebhookWithManager,
		securitygrouprule.SetupWebhookWithManager,
		subnet.SetupWebhookWithManager,
		databasededicated.SetupWebhookWithManager,
		databaseiambinding.SetupWebhookWithManager,
		databaseiammember.SetupWebhookWithManager,
		databaseserverless.SetupWebhookWithManager,
	} {
		if err := setup(mgr); err != nil {
			return err
		}
	}
	return nil
}
